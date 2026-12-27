# This program is copyright 2026 Percona LLC and/or its affiliates.
# Feedback and improvements are welcome.
#
# THIS PROGRAM IS PROVIDED "AS IS" AND WITHOUT ANY EXPRESS OR IMPLIED
# WARRANTIES, INCLUDING, WITHOUT LIMITATION, THE IMPLIED WARRANTIES OF
# MERCHANTIBILITY AND FITNESS FOR A PARTICULAR PURPOSE.
#
# This program is free software; you can redistribute it and/or modify it under
# the terms of the GNU General Public License as published by the Free Software
# Foundation, version 2; OR the Perl Artistic License.  On UNIX and similar
# systems, you can issue `man perlgpl' or `man perlartistic' to read these
# licenses.
#
# You should have received a copy of the GNU General Public License, version 2
# along with this program; if not, see <https://www.gnu.org/licenses/>.
# ###########################################################################
# RowBinaryLogParser package
# ###########################################################################
{
# Package: RowBinaryLogParser
# RowBinaryLogParser parses row-based (and mixed) binary logs converted to text
# by mysqlbinlog --verbose --base64-output=DECODE-ROWS.
#
# This is separate from BinaryLogParser on purpose.  BinaryLogParser is also
# used by pt-upgrade, which executes the events it is given, and what this
# module returns for row events is not always executable SQL.
#
# One statement can write many row events (they are split at
# binlog_row_event_max_size) for many tables (joins, triggers), so row events
# are collected until the one flagged STMT_END_F.  Then:
#   * if the log has a Rows_query event (binlog_rows_query_log_events=ON and
#     mysqlbinlog -vv), one event with the original SQL is returned;
#   * else, one event for each operation and table is returned, because it is
#     not possible to know which table the statement itself named.
package RowBinaryLogParser;

use strict;
use warnings FATAL => 'all';
use English qw(-no_match_vars);
use constant PTDEBUG => $ENV{PTDEBUG} || 0;

my $ident  = qr/`(?:[^`]|``)*`/;
my $header = qr/^#(\d{6}\s+\d{1,2}:\d\d:\d\d)\s+server\s+id\s+(\d+)\s+end_log_pos\s+(\d+)\s+(CRC32\s+0x[a-f0-9]{8}\s+)?(.*)$/;

# What mysqlbinlog 9 changes when it prints the original SQL.
my %unescape = (
   '\\' => '\\',
   b    => "\b",
   r    => "\r",
   t    => "\t",
);

my %verb_for = (
   Write  => 'INSERT INTO',
   Update => 'UPDATE',
   Delete => 'DELETE FROM',
);

# Sub: new
#
# Parameters:
#   %args - Arguments
#
# Returns:
#   RowBinaryLogParser object
sub new {
   my ( $class, %args ) = @_;
   my $self = {};
   bless $self, $class;
   $self->_reset();
   return $self;
}

# Forget everything about the current input.
sub _reset {
   my ( $self ) = @_;
   $self->{pos}        = undef;  # byte offset of the next line
   $self->{delim}      = ';';
   $self->{offset}     = undef;  # last "# at N"
   $self->{hdr}        = undef;  # current binlog event header
   $self->{sql}        = undef;  # lines of an unfinished SQL statement
   $self->{rows_query} = undef;  # lines of original SQL being read
   $self->{stmt}       = undef;  # current row-based statement
   $self->{db}         = undef;  # last USE
   $self->{thread_id}  = undef;
   $self->{timestamp}  = undef;
   $self->{escaped}    = undef;  # true if mysqlbinlog escapes original SQL
   $self->{warned}     = {};     # to print each warning once
   $self->{queue}      = [];     # events ready to return
   return;
}

# Sub: parse_event
#   Return the next event.  This has the same interface as the parse_event
#   subs of the other *Parser.pm modules.
#
# Parameters:
#   %args - Arguments
#
# Required Arguments:
#   next_event - Coderef that returns the next line of the input
#   tell       - Coderef that tells the file position being read in the input
#
# Optional Arguments:
#   oktorun - Coderef to tell caller that there are no more events
#   stats   - Hashref of counters
#
# Returns:
#   Hashref representing one event and its attributes and values
sub parse_event {
   my ( $self, %args ) = @_;
   my @required_args = qw(next_event tell);
   foreach my $arg ( @required_args ) {
      die "I need a $arg argument" unless $args{$arg};
   }
   my ($next_event, $tell) = @args{@required_args};

   local $INPUT_RECORD_SEPARATOR = "\n";
   if ( !defined $self->{pos} ) {
      $self->{pos} = $tell->();
      # tell() is -1 if the input is a pipe.
      $self->{pos} = 0 if !defined $self->{pos} || $self->{pos} < 0;
      # If this is not the beginning (--resume), then DELIMITER is not seen,
      # but mysqlbinlog always uses the same one.
      $self->{delim} = '/*!*/;' if $self->{pos};
   }

   while ( !@{$self->{queue}} ) {
      my $line = $next_event->();
      if ( !defined $line ) {
         $self->_end_of_input();
         last;
      }
      my $pos = $self->{pos};
      $self->{pos} += length($line);
      chomp $line;
      # The original SQL can have its own \r\n.
      $line =~ s/\r\z// unless $self->{rows_query};
      $self->_parse_line($line, $pos);
   }

   $tell->();  # callers use this to save the position and to show progress
   if ( my $event = shift @{$self->{queue}} ) {
      if ( $args{stats} ) {
         $args{stats}->{events_read}++;
         $args{stats}->{events_parsed}++;
      }
      return $event;
   }

   $self->_reset();  # the next call may be for another file
   $args{oktorun}->(0) if $args{oktorun};
   return;
}

sub _parse_line {
   my ( $self, $line, $pos ) = @_;

   # Inside SQL nothing but the delimiter is special, not even lines which
   # look like event headers, because they can be part of a string.
   if ( $self->{sql} ) {
      $self->_parse_sql($line);
      return;
   }

   # In the original SQL, "# " is before each line, so a header in the SQL is
   # "# #260101..." and cannot be confused with a real one.  But "at 123" in
   # the SQL is the same as a real offset, so lines are collected until a real
   # header, and then the last "# at N", which belongs to it, is removed.
   if ( $self->{rows_query} && $line =~ m/^# (.*)$/ ) {
      push @{$self->{rows_query}}, $1;
      return;
   }

   if ( $line =~ $header ) {
      my ($ts, $server_id, $end_log_pos, $crc, $rest) = ($1, $2, $3, $4, $5);
      $self->_end_rows_query();
      $self->_end_statement() if $self->{stmt} && $self->{stmt}->{ended};
      $self->{hdr} = {
         pos_in_log  => $pos,
         ts          => $ts,
         server_id   => $server_id,
         end_log_pos => $end_log_pos,
         offset      => $self->{offset},
         crc_size    => $crc ? 4 : 0,
      };
      $self->_parse_header($rest);
   }
   elsif ( $line =~ m/^# at (\d+)$/ ) {
      $self->{offset} = $1;
      $self->_end_statement() if $self->{stmt} && $self->{stmt}->{ended};
   }
   elsif ( $line =~ m/^### (INSERT INTO|UPDATE|DELETE FROM) ($ident\.$ident)/ ) {
      my ($verb, $table) = ($1, $2);
      if ( my $stmt = $self->{stmt} ) {
         $self->_add_target($verb, $table)->{rows}++;
         $stmt->{rows}++;
      }
   }
   elsif ( $line =~ m/^DELIMITER (\S+)/ ) {
      $self->{delim} = $1;
   }
   elsif ( $line =~ m/^#/ || $line !~ m/\S/ ) {
      # Other comments: column values, GTID info, etc.
   }
   else {
      $self->{sql} = [];
      $self->_parse_sql($line);
   }

   return;
}

# Parse what is after the common part of an event header, e.g.
# "Write_rows: table id 108 flags: STMT_END_F".
sub _parse_header {
   my ( $self, $rest ) = @_;
   my $hdr = $self->{hdr};
   my ($type) = $rest =~ m/^(\w+)/;
   $hdr->{type} = $type = defined $type ? $type : '';
   PTDEBUG && _d('Event type:', $type, 'at', $hdr->{offset});

   if ( $type eq 'Rows_query' ) {
      $self->_new_statement();
      $self->{rows_query} = [];
   }
   elsif ( $type eq 'Table_map' ) {
      my ($table, $id) = $rest =~ m/($ident\.$ident) mapped to number (\d+)/;
      $self->_new_statement() if !$self->{stmt};
      $self->{stmt}->{tables}->{$id} = $table if defined $id;
   }
   elsif ( my ($op) = $type =~ m/^(Write|Update|Delete)_(?:compressed_)?rows/ ) {
      $self->_new_statement() if !$self->{stmt};
      my $stmt = $self->{stmt};
      my ($id) = $rest =~ m/table id (\d+)/;
      if ( defined $id && $stmt->{tables}->{$id} ) {
         $self->_add_target($verb_for{$op}, $stmt->{tables}->{$id});
      }
      $stmt->{row_events}++;
      $stmt->{ended} = 1 if $rest =~ m/flags:.*\bSTMT_END_F\b/;
   }
   elsif ( $type =~ m/_rows/ && $rest =~ m/table id \d+/ ) {
      # Do not let the report be wrong without saying so.
      warn "Unknown row event type $type is ignored; row counts may be too low\n"
         unless $self->{warned}->{$type}++;
   }
   elsif ( $self->{stmt} ) {
      # Something else began before the statement's last row event.
      $self->_end_statement();
   }

   if ( $type =~ m/^(?:Query|Query_compressed|Execute_load_query)$/ ) {
      $hdr->{is_query}     = 1;
      ($hdr->{thread_id})  = $rest =~ m/thread_id=(\d+)/;
      ($hdr->{exec_time})  = $rest =~ m/exec_time=(\d+)/;
      ($hdr->{error_code}) = $rest =~ m/error_code=(\d+)/;
      $self->{thread_id}   = $hdr->{thread_id};
   }

   return;
}

sub _new_statement {
   my ( $self ) = @_;
   $self->_end_statement() if $self->{stmt};
   $self->{stmt} = {
      hdr     => $self->{hdr},
      tables  => {},   # table id => `db`.`tbl`
      target  => {},   # "verb table" => { ... }
      targets => [],   # same, in order
   };
   return;
}

sub _add_target {
   my ( $self, $verb, $table ) = @_;
   my $stmt = $self->{stmt};
   my $arg  = "$verb $table";
   if ( !$stmt->{target}->{$arg} ) {
      my ($db) = $table =~ m/^`((?:[^`]|``)*)`/;
      $db =~ s/``/`/g;
      $stmt->{target}->{$arg} = { arg => $arg, db => $db };
      push @{$stmt->{targets}}, $stmt->{target}->{$arg};
   }
   return $stmt->{target}->{$arg};
}

sub _end_rows_query {
   my ( $self ) = @_;
   my $lines = $self->{rows_query};
   return unless $lines;
   $self->{rows_query} = undef;
   if ( @$lines && $lines->[-1] =~ m/^at (\d+)$/ ) {
      $self->{offset} = $1;
      pop @$lines;
   }
   my $sql = $self->_unescape_rows_query(join("\n", @$lines));
   $sql =~ s/[\s;]+\z//;
   $self->{stmt}->{sql} = $sql if $self->{stmt} && length $sql;
   return;
}

# mysqlbinlog 9 prints the original SQL with \\, \b, \r and \t escaped, but
# mysqlbinlog 8 does not, and the output does not say which one wrote it.  If
# 'it\'s' is printed as 'it\\'s' then the string seems to end too early, so
# the query gets the wrong fingerprint.  But the size of the event is known, so
# the real length of the SQL is, too: only one of the two can match it.
sub _unescape_rows_query {
   my ( $self, $sql ) = @_;
   return $sql unless $sql =~ m/\\/;

   (my $unescaped = $sql) =~ s/\\([\\brt])/$unescape{$1}/g;
   my $hdr = $self->{stmt}->{hdr};
   # common header (19) + unused length (1) + SQL + checksum
   my $length = defined $hdr->{offset}
              ? $hdr->{end_log_pos} - $hdr->{offset} - 20 - $hdr->{crc_size}
              : 0;

   if ( $length >= length($sql) ) {
      # It is less if there are blank lines: mysqlbinlog 8 does not print them.
      $self->{escaped} = 0;
   }
   elsif ( $length == length($unescaped) ) {
      $self->{escaped} = 1;
   }
   elsif ( !defined $self->{escaped}
           && $sql =~ m/\\\\/ && !$self->{warned}->{escaped}++ ) {
      # Events in compressed transactions do not have their own positions.
      warn "Cannot tell if mysqlbinlog escaped the original SQL, so queries "
         . "with backslashes may not be grouped correctly\n";
   }
   return $self->{escaped} ? $unescaped : $sql;
}

# Queue the events for the current row-based statement.
sub _end_statement {
   my ( $self ) = @_;
   my $stmt = $self->{stmt};
   $self->{stmt} = undef;
   return unless $stmt && $stmt->{row_events};

   if ( !$stmt->{ended} ) {
      warn "Row-based statement at offset "
         . (defined $stmt->{hdr}->{offset} ? $stmt->{hdr}->{offset} : '?')
         . " is incomplete; its row count may be too low\n";
   }
   if ( !$stmt->{rows} && !$self->{warned}->{rows}++ ) {
      warn "Row events are not decoded so rows cannot be counted.  Use "
         . "mysqlbinlog --verbose --base64-output=DECODE-ROWS\n";
   }

   if ( $stmt->{sql} ) {
      # Only the server knows the statement's default db, but if all its
      # tables are in one db then that is as good.
      my %dbs = map { $_->{db} => 1 } @{$stmt->{targets}};
      my ($db, @others) = keys %dbs;
      $self->_queue_event(
         $stmt->{hdr},
         arg  => $stmt->{sql},
         db   => @others ? undef : $db,
         rows => $stmt->{rows},
      );
   }
   else {
      foreach my $target ( @{$stmt->{targets}} ) {
         $self->_queue_event($stmt->{hdr}, %$target);
      }
   }
   return;
}

# Collect SQL until the delimiter.
sub _parse_sql {
   my ( $self, $line ) = @_;
   my $delim = quotemeta $self->{delim};
   my $done  = $line =~ s/$delim\s*\z//;
   push @{$self->{sql}}, $line;
   return unless $done;

   my $sql = join("\n", @{$self->{sql}});
   $self->{sql} = undef;
   $sql =~ s/\A\s+//;
   $sql =~ s/\s+\z//;

   if ( $sql =~ m/\Ause ($ident|\S+)\z/i ) {
      ($self->{db} = $1) =~ s/\A`|`\z//g;
   }
   elsif ( $sql =~ m/\ASET TIMESTAMP=(\d+)/i ) {
      $self->{timestamp} = $1;
   }
   elsif (    !length $sql
           || !$self->{hdr}
           || !$self->{hdr}->{is_query}
           || $sql =~ m{\A/\*!.*\*/\z}s            # /*!80014 SET ... */
           || $sql =~ m/\ASET \@\@session\./i      # sql_mode, charset, etc.
           || $sql =~ m/\A(?:BEGIN|COMMIT|ROLLBACK|SAVEPOINT|XA)\b/i )
   {
      PTDEBUG && _d('Not a query:', $sql);
   }
   else {
      my $hdr = $self->{hdr};
      $self->_queue_event(
         $hdr,
         arg        => $sql,
         db         => $self->{db},
         Stmt_time  => $hdr->{exec_time},
         error_code => $hdr->{error_code},
      );
   }
   return;
}

sub _queue_event {
   my ( $self, $hdr, %args ) = @_;
   my %event = (
      cmd         => 'Query',
      arg         => $args{arg},
      bytes       => length($args{arg}),
      pos_in_log  => $hdr->{pos_in_log},
      ts          => $hdr->{ts},
      server_id   => $hdr->{server_id},
      end_log_pos => $hdr->{end_log_pos},
      # Row events have no execution time, but pt-query-digest needs this
      # attribute so, like GeneralLogParser, we fake it.  Statement events have
      # a time, but it is Stmt_time: if only some events had a Query_time then
      # they would be 100% of the total and --limit would hide all others.
      Query_time  => 0,
   );
   my %optional = (
      offset        => $hdr->{offset},
      db            => $args{db},
      timestamp     => $self->{timestamp},
      Thread_id     => $self->{thread_id},
      Rows_affected => $args{rows},
      Stmt_time     => $args{Stmt_time},
      error_code    => $args{error_code},
   );
   foreach my $attrib ( keys %optional ) {
      $event{$attrib} = $optional{$attrib} if defined $optional{$attrib};
   }
   push @{$self->{queue}}, \%event;
   return;
}

sub _end_of_input {
   my ( $self ) = @_;
   $self->_end_rows_query();
   $self->_end_statement();
   if ( $self->{sql} ) {
      warn "Input ends inside a SQL statement; the statement is ignored\n";
      $self->{sql} = undef;
   }
   return;
}

sub _d {
   my ($package, undef, $line) = caller 0;
   @_ = map { (my $temp = $_) =~ s/\n/\n# /g; $temp; }
        map { defined $_ ? $_ : 'undef' }
        @_;
   print STDERR "# $package:$line $PID ", join(' ', @_), "\n";
}

1;
}
# ###########################################################################
# End RowBinaryLogParser package
# ###########################################################################
