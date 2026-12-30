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
# PMMReporter package
# ###########################################################################
{
# Package: PMMReporter
# PMMReporter reports a tool run to PMM (Percona Monitoring and Management)
# as metrics.  It sends them to the vmagent of the PMM client on the host
# where the tool runs, which forwards them to the PMM server.  No PMM
# credentials and no write access to PMM's folders are needed.
#
# While the tool runs, a small child process sends a heartbeat
# (pt_run_active and progress) every --pmm-heartbeat seconds and whenever
# the tool enters a new stage, so the tool never waits on the network.
# When the tool ends, the child sends the run record (pt_run_* metrics with
# an outcome label) and exits.  If the tool is killed with SIGKILL, the
# child sees its pipe close and records the run with outcome "killed".  A
# tool without signal handlers can use <exit_on_signals()> so that a run
# stopped by HUP, INT or TERM is recorded as "interrupted".
#
# Nothing here may make the tool fail: every public method traps its own
# errors, and a PMM problem is reported as one warning.
package PMMReporter;

use strict;
use warnings FATAL => 'all';
use English qw(-no_match_vars);
use constant PTDEBUG => $ENV{PTDEBUG} || 0;

use POSIX ();
use Socket ();
use IO::Handle;
use Time::HiRes ();
use Sys::Hostname ();

# Longest label value sent, in characters.  The redacted command is the
# only long one.
use constant MAX_LABEL_LENGTH => 1024;

# Most label sets counted for one event (see <event_count()>).  Events
# beyond that are counted together with the label overflow="yes", so a
# run with, say, thousands of tables that differ cannot flood PMM.
use constant MAX_EVENT_LABEL_SETS => 100;

# Sub: new
#
# Required Arguments:
#   tool - Tool name, e.g. pt-online-schema-change
#
# Optional Arguments:
#   version   - Tool version
#   agent_url - pmm-agent API URL (default http://127.0.0.1:7777)
#   push_url  - vmagent import URL; found through pmm-agent if not given
#   service   - PMM service name of the target (--pmm-target)
#   target    - host:port the tool connects to
#   db        - Database
#   table     - Table
#   command   - Redacted command line, or undef to send none
#   dry_run   - True if the tool does not change anything
#   heartbeat - Seconds between heartbeats (default 15)
#   timeout   - HTTP timeout in seconds (default 3)
#   fork      - Use a child process for heartbeats (default 1)
#   info      - Arrayref of [name, value] pairs: more labels for pt_run_info,
#               e.g. [[host2 => 'db2:3306']].  Names must not be taken by
#               other labels; empty values are left out.
#
# Returns:
#   PMMReporter object
sub new {
   my ( $class, %args ) = @_;
   foreach my $arg ( qw(tool) ) {
      die "I need a $arg argument" unless $args{$arg};
   }
   my $command = $args{command};
   if ( defined $command && length $command > MAX_LABEL_LENGTH ) {
      $command = substr($command, 0, MAX_LABEL_LENGTH - 3) . '...';
   }
   my $self = {
      tool       => $args{tool},
      version    => $args{version},
      agent_url  => $args{agent_url} || 'http://127.0.0.1:7777',
      push_url   => $args{push_url},
      service    => $args{service},
      target     => $args{target},
      db         => $args{db},
      table      => $args{table},
      command    => $command,
      dry_run    => $args{dry_run} ? 1 : 0,
      heartbeat  => $args{heartbeat} || 15,
      timeout    => $args{timeout}   || 3,
      fork       => exists $args{fork} ? $args{fork} : 1,
      user       => $args{user} || _os_user(),
      node_name  => $args{node_name},
      start_time => $args{start_time} || Time::HiRes::time(),
      run_id     => $args{run_id},
      info       => _info_labels($args{info}),
      enabled    => 0,
      finished   => 0,
      rows_sent_at => 0,
      counts_sent_at => 0,
   };
   bless $self, $class;
   $self->{run_id} ||= _make_run_id($self->{start_time});
   $self->{state} = {
      stage        => undef,
      stage_start  => undef,
      stage_order  => [],
      stage_secs   => {},
      stale_stages => [],
      rows         => undef,
      estimate     => undef,
      ended        => 0,
      outcome      => undef,
      exit_status  => undef,
      end_time     => undef,
      reason       => undef,
      counts       => {},
      count_order  => [],
   };
   return $self;
}

sub run_id  { return $_[0]->{run_id};  }
sub enabled { return $_[0]->{enabled}; }

# Sub: start
#   Find the PMM client, say whether this run will be reported, and start
#   reporting.  Never dies.
#
# Returns:
#   True if the run is being reported
sub start {
   my ( $self ) = @_;
   $self->{owner_pid} = $PID;
   my $ok = eval {
      my ($found, $msg) = $self->detect();
      if ( !$found ) {
         warn "PMM: $msg. This run will not be reported to PMM.\n";
         return 0;
      }
      print "PMM: reporting run $self->{run_id} to PMM through the PMM "
         . "client on this host (node $self->{node_name}).\n";
      $self->{enabled} = 1;
      $self->_apply_line(_line('stage', 'prepare'));
      if ( !($self->{fork} && $self->_spawn()) ) {
         PTDEBUG && _d('Reporting without a child process');
         $self->_push_live();
      }
      return 1;
   };
   if ( $EVAL_ERROR ) {
      warn "PMM: cannot start reporting to PMM: $EVAL_ERROR";
      $self->{enabled} = 0;
      return 0;
   }
   return $ok;
}

# Sub: detect
#   Find where to send metrics.  Uses --pmm-push-url if given, else asks
#   pmm-agent for its vmagent port, then checks that vmagent answers.
#
# Returns:
#   (found, message)
sub detect {
   my ( $self ) = @_;
   my ($status, $error) = $self->_agent_status();
   if ( $status && $status->{node_name} ) {
      $self->{node_name} ||= $status->{node_name};
   }
   if ( !$self->{push_url} ) {
      if ( !$status ) {
         return (0, "no PMM client found on this host (cannot reach "
            . "pmm-agent at $self->{agent_url}: $error)");
      }
      if ( !$status->{vmagent_port} ) {
         return (0, "the PMM client on this host has no vmagent");
      }
      if ( ($status->{vmagent_status} || '') !~ m/RUNNING/ ) {
         return (0, "the vmagent of the PMM client on this host is not "
            . "running (status " . ($status->{vmagent_status} || 'unknown')
            . ")");
      }
      my ($host) = $self->{agent_url} =~ m{^https?://([^:/]+)};
      $host ||= '127.0.0.1';
      $self->{push_url} = "http://$host:$status->{vmagent_port}"
                        . "/api/v1/import/prometheus";
   }
   $self->{node_name} ||= Sys::Hostname::hostname();

   my ($base) = $self->{push_url} =~ m{^(https?://[^/]+)};
   if ( !$base ) {
      return (0, "invalid PMM push URL $self->{push_url}");
   }
   my $res = $self->_http('GET', "$base/health");
   if ( !$res->{success} ) {
      return (0, "cannot reach the PMM client's vmagent at $base: "
         . _reason($res));
   }
   PTDEBUG && _d('Pushing to', $self->{push_url}, 'node', $self->{node_name});
   return (1, 'ok');
}

# Sub: stage
#   Record that the tool entered a stage, e.g. copy_rows.
sub stage {
   my ( $self, $name ) = @_;
   return unless $self->_owner() && !$self->{finished} && $name;
   my $current = $self->{state}->{stage};
   return if defined $current && $current eq $name;
   eval { $self->_event('stage', $name) };
   PTDEBUG && $EVAL_ERROR && _d($EVAL_ERROR);
   return;
}

# Sub: rows_estimate
#   Record how many rows the tool expects to process.
sub rows_estimate {
   my ( $self, $n ) = @_;
   return unless $self->_owner() && !$self->{finished} && defined $n;
   eval { $self->_event('estimate', int($n)) };
   PTDEBUG && $EVAL_ERROR && _d($EVAL_ERROR);
   return;
}

# Sub: rows_copied
#   Record rows processed so far.  Cheap: sends at most one update every
#   few seconds.
sub rows_copied {
   my ( $self, $n ) = @_;
   return unless $self->_owner() && !$self->{finished} && defined $n;
   $self->{rows_pending} = int($n);
   my $now = Time::HiRes::time();
   return if $now - $self->{rows_sent_at} < $self->_min_interval();
   eval { $self->_flush_rows($now) };
   PTDEBUG && $EVAL_ERROR && _d($EVAL_ERROR);
   return;
}

# Sub: event_count
#   Count an event, e.g. a replica restart.  Events with the same name
#   and labels are counted together.  After MAX_EVENT_LABEL_SETS label
#   sets for one event, further label sets are counted under the single
#   label overflow="yes".  The child process sends at most one
#   update every few seconds, so a fast repeating event does not flood
#   PMM, and it sends the last count when that time has passed even if no
#   more events come.  Without a child, the count is sent at most every few
#   seconds and when the run ends.
#
# Parameters:
#   $event  - Event name, e.g. restart
#   $labels - Arrayref of [name, value] pairs, e.g. [[errno => 1062]]
#   $n      - How many events (default 1)
sub event_count {
   my ( $self, $event, $labels, $n ) = @_;
   return unless $self->_owner() && !$self->{finished} && $event;
   $n = 1 unless defined $n;
   return unless $n =~ m/^\d+$/ && $n > 0;
   eval {
      my @pairs = map { [ $_->[0], defined $_->[1] ? $_->[1] : '' ] }
                  @{$labels || []};
      my $key = join("\t", $event, map { "$_->[0]=$_->[1]" } @pairs);
      if ( !exists $self->{counts_total}->{$key} ) {
         if ( ++$self->{label_sets}->{$event} > MAX_EVENT_LABEL_SETS ) {
            $key = "$event\toverflow=yes";
         }
      }
      $n = $self->{counts_total}->{$key} += $n;
      my $now = Time::HiRes::time();
      $self->{counts_pending}->{$key} = [ $n, $now ];
      if ( $self->{writer}
           || $now - $self->{counts_sent_at} >= $self->_min_interval() ) {
         $self->_flush_counts($now);
      }
   };
   PTDEBUG && $EVAL_ERROR && _d($EVAL_ERROR);
   return;
}

# Sub: note_reason
#   Record a short reason why the run ends, e.g. "run-time reached".
#   Sent with the run record.  The last reason given wins.
sub note_reason {
   my ( $self, $reason ) = @_;
   return unless defined $reason && length $reason;
   $reason =~ s/\s+/ /g;
   $reason =~ s/^ | $//g;
   $reason = substr($reason, 0, 197) . '...' if length $reason > 200;
   $self->{reason} = $reason;
   return;
}

# Sub: note_signal
#   Record that the tool is stopping because of a signal.
sub note_signal {
   my ( $self, $signal ) = @_;
   $self->{signal} = $signal || 'unknown';
   return;
}

# Sub: exit_on_signals
#   For a tool with no handler of its own for these signals.  When one
#   comes, tell the child process at once, then let the signal kill the
#   tool as it would without --pmm-push: the exit is unchanged, and the
#   child records the run as interrupted.  The handler runs immediately,
#   even while a query runs (Perl's usual %SIG handlers wait until the
#   query returns), so it does as little as it can: one write to the pipe,
#   then the signal's default action.  It is removed by <finish()>.
#
# Parameters:
#   @signals - Signal names (default HUP INT TERM)
#
# Returns:
#   True if the handlers were installed: only with a child process
sub exit_on_signals {
   my ( $self, @signals ) = @_;
   return 0 unless $self->_owner() && !$self->{finished} && $self->{writer};
   @signals = qw(HUP INT TERM) unless @signals;
   my $ok = eval {
      my $writer = $self->{writer};
      foreach my $name ( @signals ) {
         my $num = _signal_number($name) or die "unknown signal $name\n";
         my $line    = "\n0\tsignal\t$name\n";
         my $default = POSIX::SigAction->new('DEFAULT');
         my $unblock = POSIX::SigSet->new($num);
         my $action  = POSIX::SigAction->new(sub {
            # Write only in the tool's process (not in a process it forked)
            # and only if the pipe is still ours: after finish() its
            # descriptor may belong to something else.
            if ( $PID == $self->{owner_pid}
                 && $self->{writer} && $self->{writer} == $writer ) {
               _send($writer, $line);
            }
            POSIX::sigaction($num, $default);
            kill $num, $PID;
            POSIX::sigprocmask(POSIX::SIG_UNBLOCK(), $unblock);
            POSIX::_exit(128 + $num);  # not reached
         }, POSIX::SigSet->new(), 0);
         $action->safe(0);
         my $old = POSIX::SigAction->new();
         POSIX::sigaction($num, $action, $old)
            or die "cannot catch SIG$name: $OS_ERROR\n";
         $self->{old_signal_actions}->{$num} = $old;
      }
      1;
   };
   if ( !$ok ) {
      PTDEBUG && _d('Cannot install signal handlers:', $EVAL_ERROR);
      $self->_restore_signals();
      return 0;
   }
   return 1;
}

# Sub: finish
#   Record the end of the run.  Safe to call more than once; only the
#   first call counts.  Does not change $?.
#
# Optional Arguments:
#   exit_status - Exit status of the tool (default 0)
#   outcome     - Override the outcome
#   reason      - Why the run ends (see <note_reason()>)
sub finish {
   my ( $self, %args ) = @_;
   return unless $self->_owner();
   return if $self->{finished};
   local $?;
   local $EVAL_ERROR;
   $self->_restore_signals();
   eval {
      my $exit_status = defined $args{exit_status} ? $args{exit_status} : 0;
      my $outcome     = $args{outcome}
                     || ( $self->{signal}  ? 'interrupted'
                        : $exit_status     ? 'failed'
                        : $self->{dry_run} ? 'dry-run'
                        :                    'ok' );
      $self->note_reason($args{reason}) if defined $args{reason};
      my $reason = $self->{reason};
      $reason = "signal $self->{signal}" if !defined $reason && $self->{signal};
      if ( defined $self->{rows_pending} ) {
         $self->_flush_rows(Time::HiRes::time());
      }
      $self->_flush_counts(Time::HiRes::time()) if $self->{counts_pending};
      $self->_event('end', $outcome, $exit_status, $reason);
      $self->{finished} = 1;

      if ( my $w = $self->{writer} ) {
         close $w;
         delete $self->{writer};
         my $child_ok = $self->_wait_child(3 * $self->{timeout} + 3);
         if ( !$child_ok && $self->{child_signal} ) {
            # The child was killed, perhaps before it read how the run
            # ended: send the run record from here.
            PTDEBUG && _d('PMM reporter child killed by signal',
               $self->{child_signal});
            $child_ok = $self->_push_final();
         }
         if ( defined $child_ok && $child_ok ) {
            print "PMM: run $self->{run_id} recorded in PMM: $outcome, "
               . _duration($self->{state}->{end_time} - $self->{start_time})
               . ".\n";
         }
      }
      elsif ( $self->{last_push_ok} ) {
         print "PMM: run $self->{run_id} recorded in PMM: $outcome, "
            . _duration($self->{state}->{end_time} - $self->{start_time})
            . ".\n";
      }
   };
   if ( $EVAL_ERROR ) {
      warn "PMM: cannot record the end of run $self->{run_id} in PMM: "
         . $EVAL_ERROR;
   }
   $self->{finished} = 1;
   return;
}

# ###########################################################################
# Metrics
# ###########################################################################

# Sub: labels
#   The labels that identify this run, as a list of [name, value] pairs.
#   Empty values are left out.
sub labels {
   my ( $self ) = @_;
   my @pairs = (
      [ tool         => $self->{tool}      ],
      [ run_id       => $self->{run_id}    ],
      [ node_name    => $self->{node_name} ],
      [ target       => $self->{target}    ],
      [ service_name => $self->{service}   ],
      [ db           => $self->{db}        ],
      [ table        => $self->{table}     ],
      [ user         => $self->{user}      ],
   );
   return [ grep { defined $_->[1] && length $_->[1] } @pairs ];
}

# Sub: live_payload
#   Metrics sent while the tool runs, in Prometheus text format.
sub live_payload {
   my ( $self ) = @_;
   my $s   = $self->{state};
   my $l   = $self->labels();
   my $out = '';
   foreach my $old ( @{$s->{stale_stages}} ) {
      $out .= format_sample('pt_run_active', $l, [[stage => $old]], 0);
   }
   $out .= format_sample('pt_run_active', $l, [[stage => $s->{stage}]],
      $s->{ended} ? 0 : 1);
   $out .= format_sample('pt_run_live_start_time_seconds', $l, [],
      $self->{start_time});
   if ( defined $s->{rows} ) {
      $out .= format_sample('pt_run_live_rows_copied', $l, [], $s->{rows});
   }
   if ( defined $s->{estimate} ) {
      $out .= format_sample('pt_run_live_rows_estimate', $l, [],
         $s->{estimate});
      if ( $s->{estimate} > 0 && defined $s->{rows} ) {
         my $ratio = $s->{rows} / $s->{estimate};
         $ratio = 1 if $ratio > 1;
         $out .= format_sample('pt_run_live_progress_ratio', $l, [], $ratio);
      }
   }
   $out .= $self->_events_payload('pt_run_live_', []);
   return $out;
}

# Sub: final_payload
#   The run record sent when the tool ends, in Prometheus text format.
sub final_payload {
   my ( $self ) = @_;
   my $s   = $self->{state};
   my $l   = $self->labels();
   my $o   = [[ outcome => $s->{outcome} || 'unknown' ]];
   my $end = defined $s->{end_time} ? $s->{end_time} : Time::HiRes::time();
   my $out = '';
   foreach my $old ( @{$s->{stale_stages}} ) {
      $out .= format_sample('pt_run_active', $l, [[stage => $old]], 0);
   }
   $out .= format_sample('pt_run_active', $l, [[stage => $s->{stage}]], 0)
      if $s->{stage};
   $out .= format_sample('pt_run_start_time_seconds', $l, $o,
      $self->{start_time});
   $out .= format_sample('pt_run_end_time_seconds', $l, $o, $end);
   $out .= format_sample('pt_run_duration_seconds', $l, $o,
      $end - $self->{start_time});
   if ( defined $s->{exit_status} && $s->{exit_status} =~ m/^-?\d+$/ ) {
      $out .= format_sample('pt_run_exit_status', $l, $o, $s->{exit_status});
   }
   if ( defined $s->{rows} ) {
      $out .= format_sample('pt_run_rows_copied', $l, $o, $s->{rows});
   }
   if ( defined $s->{estimate} ) {
      $out .= format_sample('pt_run_rows_estimate', $l, $o, $s->{estimate});
   }
   foreach my $stage ( @{$s->{stage_order}} ) {
      $out .= format_sample('pt_run_stage_seconds', $l,
         [ @$o, [stage => $stage] ], $s->{stage_secs}->{$stage});
   }
   $out .= $self->_events_payload('pt_run_', $o);
   my @info = (
      @$o,
      [ version    => $self->{version} ],
      [ last_stage => $s->{stage}      ],
      [ dry_run    => $self->{dry_run} ? 'yes' : 'no' ],
      [ reason     => $s->{reason}     ],
   );
   push @info, @{$self->{info}};
   push @info, [ command => $self->{command} ] if defined $self->{command};
   $out .= format_sample('pt_run_info', $l,
      [ grep { defined $_->[1] && length $_->[1] } @info ], 1);
   return $out;
}

# Event counts and the time of the last event of each kind:
# <prefix>events{event,...} and <prefix>last_event_time_seconds{event}.
sub _events_payload {
   my ( $self, $prefix, $extra ) = @_;
   my $s   = $self->{state};
   my $l   = $self->labels();
   my $out = '';
   my (%last, @events);
   foreach my $key ( @{$s->{count_order}} ) {
      my $c = $s->{counts}->{$key};
      $out .= format_sample($prefix . 'events', $l,
         [ @$extra, [event => $c->{event}], @{$c->{labels}} ], $c->{n});
      push @events, $c->{event} unless exists $last{$c->{event}};
      $last{$c->{event}} = $c->{last}
         if !defined $last{$c->{event}} || $c->{last} > $last{$c->{event}};
   }
   foreach my $event ( @events ) {
      $out .= format_sample($prefix . 'last_event_time_seconds', $l,
         [ @$extra, [event => $event] ], $last{$event});
   }
   return $out;
}

# Sub: format_sample
#   One line of Prometheus text format.
sub format_sample {
   my ( $name, $labels, $extra, $value ) = @_;
   # A label in $extra with the name of one in $labels replaces it (e.g. an
   # event's db label replaces the run's): a sample must not have the same
   # label twice.
   my (@pairs, %pos);
   foreach my $p ( @{$labels || []}, @{$extra || []} ) {
      next unless defined $p->[1];
      if ( exists $pos{$p->[0]} ) {
         $pairs[ $pos{$p->[0]} ] = $p;
      }
      else {
         $pos{$p->[0]} = scalar @pairs;
         push @pairs, $p;
      }
   }
   my $l = join(',',
      map  { $_->[0] . '="' . escape_label_value($_->[1]) . '"' } @pairs);
   return $name . ($l ? "{$l}" : '') . ' ' . _number($value) . "\n";
}

sub escape_label_value {
   my ( $v ) = @_;
   $v = '' unless defined $v;
   $v =~ s/\\/\\\\/g;
   $v =~ s/"/\\"/g;
   $v =~ s/\n/\\n/g;
   $v =~ s/\r//g;
   return $v;
}

# ###########################################################################
# Helpers the tools call to build the arguments of new()
# ###########################################################################

# Sub: redact_command
#   The command line with passwords replaced by ***, shell-quoted.
#
# Parameters:
#   $tool - Tool name
#   @args - Command line arguments (@ARGV before option parsing)
sub redact_command {
   my ( $tool, @args ) = @_;
   return join(' ', $tool, map { _shell_quote($_) } redact_args(@args));
}

sub redact_args {
   my ( @args ) = @_;
   my @out;
   my $redact_next = 0;
   foreach my $arg ( @args ) {
      my $v = defined $arg ? $arg : '';
      if ( $redact_next ) {
         push @out, '***';
         $redact_next = 0;
         next;
      }
      if ( $v =~ m/^(--?[\w-]*password[\w-]*)=/i ) {
         push @out, "$1=***";
         next;
      }
      if ( $v =~ m/^--?[\w-]*password[\w-]*$/i || $v eq '-p' ) {
         push @out, $v;
         $redact_next = 1;
         next;
      }
      if ( $v =~ m/^-p./ ) {
         push @out, '-p***';
         next;
      }
      if ( $v =~ m/^(--[\w-]+=)(.*)\z/s ) {
         push @out, $1 . _redact_dsn($2);
         next;
      }
      push @out, _redact_dsn($v);
   }
   return @out;
}

sub _redact_dsn {
   my ( $s ) = @_;
   my $part = qr/[A-Za-z]=(?:\\.|[^,\\])*/;
   return $s unless $s =~ m/\A$part(?:,$part)*\z/s;
   $s =~ s/(\A|,)p=(?:\\.|[^,\\])*/$1p=***/g;
   return $s;
}

sub _shell_quote {
   my ( $s ) = @_;
   return "''" unless length $s;
   return $s if $s =~ m{\A[\w@%+=:,./*-]+\z};
   $s =~ s/'/'\\''/g;
   return "'$s'";
}

# Sub: dsn_target
#   The address the tool connects to, as host:port, from a DSN hashref.
#   Reads host and port from the [client] group of F= if the DSN does not
#   give them.
sub dsn_target {
   my ( $dsn ) = @_;
   return unless $dsn && ref $dsn;
   my ($host, $port, $socket) = @{$dsn}{qw(h P S)};
   if ( (!$host || !$port) && $dsn->{F} ) {
      my $cnf = _read_client_cnf($dsn->{F});
      $host   ||= $cnf->{host};
      $port   ||= $cnf->{port};
      $socket ||= $cnf->{socket};
   }
   if ( $host && $host ne 'localhost' ) {
      return $host . ':' . ($port || 3306);
   }
   return $socket ? "localhost:$socket" : 'localhost';
}

sub _read_client_cnf {
   my ( $file ) = @_;
   my %cnf;
   $file =~ s{^~(?=/)}{$ENV{HOME} || ''}e;
   open my $fh, '<', $file or return \%cnf;
   my $in_client = 0;
   while ( my $line = <$fh> ) {
      if ( $line =~ m/^\s*\[\s*([\w-]+)\s*\]/ ) {
         $in_client = lc($1) eq 'client' ? 1 : 0;
         next;
      }
      next unless $in_client;
      if ( $line =~ m/^\s*(host|port|socket)\s*=\s*(.*?)\s*$/i ) {
         my ($k, $v) = (lc $1, $2);
         $v =~ s/^(["'])(.*)\1$/$2/;
         $cnf{$k} = $v;
      }
   }
   close $fh;
   return \%cnf;
}

# Sub: parse_agent_status
#   Read pmm-agent's /local/Status JSON.
#
# Returns:
#   Hashref with node_name, vmagent_port and vmagent_status, or undef if
#   the document is not a pmm-agent status
sub parse_agent_status {
   my ( $json ) = @_;
   return unless defined $json && length $json;
   my %st;
   my $data = eval { require JSON::PP; JSON::PP->new->decode($json) };
   if ( $data && ref $data eq 'HASH' ) {
      $st{node_name} = $data->{node_name} || $data->{nodeName};
      my $agents = $data->{agents_info} || $data->{agentsInfo} || [];
      foreach my $agent ( ref $agents eq 'ARRAY' ? @$agents : () ) {
         next unless ref $agent eq 'HASH';
         my $type = $agent->{agent_type} || $agent->{agentType} || '';
         next unless $type eq 'AGENT_TYPE_VM_AGENT';
         $st{vmagent_port}   = $agent->{listen_port} || $agent->{listenPort};
         $st{vmagent_status} = $agent->{status};
      }
   }
   else {
      ($st{node_name}) = $json =~ m/"node_?[nN]ame"\s*:\s*"((?:[^"\\]|\\.)*)"/;
      if ( $json =~ m/(\{[^{}]*"AGENT_TYPE_VM_AGENT"[^{}]*\})/ ) {
         my $agent = $1;
         ($st{vmagent_port})   = $agent =~ m/"listen_?[pP]ort"\s*:\s*(\d+)/;
         ($st{vmagent_status}) = $agent =~ m/"status"\s*:\s*"([^"]*)"/;
      }
   }
   return unless $st{node_name} || $st{vmagent_port};
   return \%st;
}

# ###########################################################################
# Internals
# ###########################################################################

# A message to the child: "time<TAB>verb<TAB>args...".
sub _line {
   my ( $verb, @args ) = @_;
   return join("\t", sprintf('%.3f', Time::HiRes::time()), $verb,
      map { my $v = defined $_ ? $_ : ''; $v =~ s/[\t\r\n]/ /g; $v } @args);
}

# Update the run state from a message.  Returns 1 if PMM should hear
# about it now, 2 if soon (not more often than _min_interval()), 0 if not.
sub _apply_line {
   my ( $self, $line ) = @_;
   my ($t, $verb, @args) = split(/\t/, $line, -1);
   return 0 unless $verb;
   my $s = $self->{state};
   if ( $verb eq 'stage' ) {
      # A stage seen before, e.g. a pause that comes and goes, is sent soon
      # rather than now, so a tool that switches often does not flood PMM.
      my $name = $args[0];
      return 0 if !$name || ($s->{stage} && $s->{stage} eq $name);
      $self->_close_stage($t);
      my $again = exists $s->{stage_secs}->{$name};
      my @stale = grep { $_ ne $name } @{$s->{stale_stages}};
      push @stale, $s->{stage}
         if $s->{stage} && !grep { $_ eq $s->{stage} } @stale;
      $s->{stale_stages} = \@stale;
      $s->{stage}        = $name;
      $s->{stage_start}  = $t;
      return $again ? 2 : 1;
   }
   elsif ( $verb eq 'rows' ) {
      $s->{rows} = $args[0];
      return 1;
   }
   elsif ( $verb eq 'estimate' ) {
      $s->{estimate} = $args[0];
      return 1;
   }
   elsif ( $verb eq 'count' ) {
      # count, n, time of last event, event, name=value...
      my ($n, $last, $event, @pairs) = @args;
      return 0 unless $event;
      my $key = join("\t", $event, @pairs);
      my $c   = $s->{counts}->{$key};
      if ( !$c ) {
         $c = $s->{counts}->{$key} = {
            event  => $event,
            labels => [ map { [ split(/=/, $_, 2) ] } @pairs ],
         };
         push @{$s->{count_order}}, $key;
      }
      $c->{n}    = $n;
      $c->{last} = $last;
      return 2;
   }
   elsif ( $verb eq 'signal' ) {
      # The tool is being killed by this signal (see exit_on_signals()).
      $s->{signal} = $args[0];
      return 0;
   }
   elsif ( $verb eq 'end' ) {
      return 0 if $s->{ended};
      $self->_close_stage($t);
      $s->{ended}       = 1;
      $s->{outcome}     = $args[0];
      $s->{exit_status} = $args[1];
      $s->{reason}      = defined $args[2] && length $args[2] ? $args[2] : undef;
      $s->{end_time}    = $t;
      return 1;
   }
   return 0;
}

# What the child records when the tool is gone without saying how it
# ended: interrupted if exit_on_signals() said which signal kills it, else
# killed.
sub _gone_line {
   my ( $self ) = @_;
   my $signal = $self->{state}->{signal};
   if ( $signal ) {
      return _line('end', 'interrupted', 128 + (_signal_number($signal) || 0),
         "signal $signal");
   }
   return _line('end', 'killed', '');
}

# Labels for pt_run_info from the info argument of new(): valid names that
# are not taken by other labels, values of at most MAX_LABEL_LENGTH.
my %taken_label = map { $_ => 1 } qw(tool run_id node_name target
   service_name db table user outcome version last_stage dry_run reason
   command stage event overflow);
sub _info_labels {
   my ( $pairs ) = @_;
   my @labels;
   foreach my $p ( @{$pairs || []} ) {
      my ($name, $value) = @$p;
      next unless defined $name && $name =~ m/^[a-z_][a-z0-9_]*$/
               && !$taken_label{$name} && defined $value && length $value;
      $value = substr($value, 0, MAX_LABEL_LENGTH - 3) . '...'
         if length $value > MAX_LABEL_LENGTH;
      push @labels, [ $name => $value ];
   }
   return \@labels;
}

sub _signal_number {
   my ( $name ) = @_;
   return unless $name && $name =~ m/^[A-Z][A-Z0-9]*$/;
   my $num = eval { no strict 'refs'; &{"POSIX::SIG$name"}() };
   return $num;
}

sub _restore_signals {
   my ( $self ) = @_;
   my $old = delete $self->{old_signal_actions} or return;
   foreach my $num ( keys %$old ) {
      eval { POSIX::sigaction($num, $old->{$num}) };
   }
   return;
}

# Shortest time between two updates caused by counts and row progress.
# Write to a socket without SIGPIPE if the other end is gone: returns
# undef and sets $! (EPIPE) instead.  The tool's SIGPIPE action is not
# touched.  Not "local $SIG{PIPE} = 'IGNORE'": on leaving the block Perl
# puts back what it last read in %SIG, which can be older than the real
# action.  The MySQL client library ignores SIGPIPE when the tool connects;
# if Perl read $SIG{PIPE} before that, the tool would then be killed by
# SIGPIPE where, without --pmm-push, a lost MySQL connection is an error it
# can retry (seen with pt-kill --execute-command).
use constant MSG_NOSIGNAL => eval { Socket::MSG_NOSIGNAL() } || 0;
sub _send {
   my ( $sock, $data ) = @_;
   return send($sock, $data, MSG_NOSIGNAL) if MSG_NOSIGNAL;
   local $SIG{PIPE} = 'IGNORE';  # only where MSG_NOSIGNAL is missing
   return syswrite($sock, $data);
}

# Reporting is on, and this is the process that started it.  A process the
# tool forks (e.g. pt-kill --execute-command) inherits the reporter; when it
# exits, the tool's END block must not record the end of the run.
sub _owner {
   my ( $self ) = @_;
   return $self->{enabled} && $self->{owner_pid} && $self->{owner_pid} == $PID;
}

sub _min_interval {
   my ( $self ) = @_;
   return $self->{heartbeat} < 5 ? $self->{heartbeat} : 5;
}

sub _close_stage {
   my ( $self, $t ) = @_;
   my $s = $self->{state};
   return unless $s->{stage} && defined $s->{stage_start};
   my $secs = $t - $s->{stage_start};
   $secs = 0 if $secs < 0;
   if ( !exists $s->{stage_secs}->{$s->{stage}} ) {
      push @{$s->{stage_order}}, $s->{stage};
      $s->{stage_secs}->{$s->{stage}} = 0;
   }
   $s->{stage_secs}->{$s->{stage}} += $secs;
   $s->{stage_start} = undef;
   return;
}

# Record an event: update our own state, then tell the child, or push
# directly if there is no child.
sub _event {
   my ( $self, @msg ) = @_;
   my $line = _line(@msg);
   my $push = $self->_apply_line($line);
   if ( my $w = $self->{writer} ) {
      return if _send($w, "$line\n");
      PTDEBUG && _d('PMM reporter child is gone:', $OS_ERROR);
      close $w;
      delete $self->{writer};
      $self->_wait_child(0);
   }
   return unless $push;
   if ( $self->{state}->{ended} ) {
      $self->{last_push_ok} = $self->_push_final();
   }
   else {
      $self->_push_live();
   }
   return;
}

sub _flush_rows {
   my ( $self, $now ) = @_;
   my $n = delete $self->{rows_pending};
   return unless defined $n;
   $self->{rows_sent_at} = $now;
   $self->_event('rows', $n);
   return;
}

sub _flush_counts {
   my ( $self, $now ) = @_;
   my $pending = delete $self->{counts_pending};
   return unless $pending;
   $self->{counts_sent_at} = $now;
   foreach my $key ( sort keys %$pending ) {
      my ($n, $last) = @{$pending->{$key}};
      $self->_event('count', $n, sprintf('%.3f', $last), split(/\t/, $key));
   }
   return;
}

sub _push_live {
   my ( $self ) = @_;
   my $ok = $self->_push($self->live_payload());
   if ( $ok ) {
      $self->{state}->{stale_stages} = [];
   }
   elsif ( !$self->{warned}++ ) {
      warn "PMM: cannot send run metrics to PMM: $self->{last_error}\n";
   }
   return $ok;
}

sub _push_final {
   my ( $self ) = @_;
   my $body = $self->final_payload();
   foreach my $try ( 1..3 ) {
      return 1 if $self->_push($body);
      Time::HiRes::sleep(0.5 * $try) if $try < 3;
   }
   warn "PMM: cannot record the end of run $self->{run_id} in PMM: "
      . "$self->{last_error}\n";
   return 0;
}

sub _push {
   my ( $self, $body ) = @_;
   PTDEBUG && _d('Push to', $self->{push_url}, $body);
   utf8::encode($body) if utf8::is_utf8($body);
   my $res = $self->_http('POST', $self->{push_url}, $body);
   return 1 if $res->{success};
   $self->{last_error} = _reason($res);
   return 0;
}

# Sub: _http
#   One HTTP request.  Plain http (pmm-agent and vmagent on this host) uses
#   a small HTTP/1.0 client, because pmm-agent answers HTTP/1.1 requests
#   with chunked responses, which HTTP::Micro cannot read.  https uses
#   HTTP::Micro.
#
# Returns:
#   Hashref like HTTP::Micro's: success, status, reason, content
sub _http {
   my ( $self, $method, $url, $body ) = @_;
   my $agent = $self->{tool} . '/' . ($self->{version} || '0');
   if ( $url =~ m{^https://}i ) {
      my $http = HTTP::Micro->new(timeout => $self->{timeout}, agent => $agent);
      my %args;
      if ( defined $body ) {
         $args{content} = $body;
         $args{headers} = { 'content-type' => 'text/plain' };
      }
      my $res = eval { $http->request($method, $url, \%args) };
      return $res if $res && ref $res eq 'HASH';
      return _http_error($EVAL_ERROR);
   }
   my $res = eval { $self->_http10($method, $url, $body, $agent) };
   return $res if $res && ref $res eq 'HASH';
   return _http_error($EVAL_ERROR);
}

sub _http_error {
   my ( $msg ) = @_;
   $msg = 'unknown error' unless defined $msg && length $msg;
   return { success => '', status => 599, reason => 'Internal Exception',
            content => $msg };
}

sub _http10 {
   my ( $self, $method, $url, $body, $agent ) = @_;
   my ($host, $port, $path) = $url =~ m{^http://([^/:?#]+)(?::(\d+))?([^#]*)}i
      or die "Cannot parse URL $url\n";
   $port ||= 80;
   $path = '/' unless length $path;
   my $timeout  = $self->{timeout};
   my $deadline = Time::HiRes::time() + $timeout;

   require IO::Socket::INET;
   my $sock = IO::Socket::INET->new(
      PeerAddr => $host,
      PeerPort => $port,
      Proto    => 'tcp',
      Timeout  => $timeout,
   ) or die "Could not connect to '$host:$port': "
          . ($EVAL_ERROR || $OS_ERROR || 'error') . "\n";
   binmode $sock;

   my $req = "$method $path HTTP/1.0\r\n"
           . "Host: $host:$port\r\n"
           . "User-Agent: $agent\r\n"
           . "Connection: close\r\n";
   if ( defined $body ) {
      $req .= "Content-Type: text/plain\r\n"
            . "Content-Length: " . length($body) . "\r\n";
   }
   $req .= "\r\n" . (defined $body ? $body : '');

   my $off = 0;
   while ( $off < length $req ) {
      _wait_io($sock, 1, $deadline) or die "Timeout sending to $host:$port\n";
      my $n = _send($sock, substr($req, $off));
      if ( !defined $n ) {
         next if $OS_ERROR == POSIX::EINTR();
         die "Cannot send to $host:$port: $OS_ERROR\n";
      }
      $off += $n;
   }

   my $resp = '';
   while ( 1 ) {
      _wait_io($sock, 0, $deadline) or die "Timeout reading from $host:$port\n";
      my $n = sysread($sock, my $buf, 65536);
      if ( !defined $n ) {
         next if $OS_ERROR == POSIX::EINTR();
         die "Cannot read from $host:$port: $OS_ERROR\n";
      }
      last if $n == 0;
      $resp .= $buf;
   }
   close $sock;

   my ($head, $content) = split(/\r?\n\r?\n/, $resp, 2);
   $content = '' unless defined $content;
   my ($status, $reason) = ($head || '') =~ m{\AHTTP/\d+\.\d+\s+(\d{3})\s*([^\r\n]*)}
      or die "Bad HTTP response from $host:$port\n";
   if ( $head =~ m/^Transfer-Encoding:\s*chunked/mi ) {
      $content = _dechunk($content);
   }
   elsif ( $head =~ m/^Content-Length:\s*(\d+)/mi ) {
      $content = substr($content, 0, $1);
   }
   return {
      success => ($status =~ m/^2/ ? 1 : ''),
      status  => $status,
      reason  => $reason,
      content => $content,
   };
}

sub _wait_io {
   my ( $fh, $write, $deadline ) = @_;
   while ( 1 ) {
      my $left = $deadline - Time::HiRes::time();
      return 0 if $left <= 0;
      my $v = '';
      vec($v, fileno($fh), 1) = 1;
      my $n = $write ? select(undef, my $w = $v, undef, $left)
                     : select(my $r = $v, undef, undef, $left);
      return 1 if $n > 0;
      next if $n < 0 && $OS_ERROR == POSIX::EINTR();
      return 0 if $n == 0;
      die "select: $OS_ERROR\n";
   }
}

sub _dechunk {
   my ( $s ) = @_;
   my $out = '';
   while ( $s =~ s/\A([0-9a-fA-F]+)[^\r\n]*\r?\n// ) {
      my $len = hex $1;
      last if $len == 0;
      $out .= substr($s, 0, $len, '');
      $s =~ s/\A\r?\n//;
   }
   return $out;
}

sub _agent_status {
   my ( $self ) = @_;
   my $url = $self->{agent_url};
   $url =~ s{/+$}{};
   my $res = $self->_http('GET', "$url/local/Status");
   return (undef, _reason($res)) unless $res->{success};
   my $st = parse_agent_status($res->{content});
   return (undef, 'the answer is not a pmm-agent status') unless $st;
   return ($st, undef);
}

# Start the child that sends heartbeats and the run record.
sub _spawn {
   my ( $self ) = @_;
   # A socket pair, not a pipe, so that the tool can write to it without
   # SIGPIPE if the child is gone (see _send()).
   my ($reader, $writer);
   socketpair($reader, $writer, Socket::AF_UNIX(), Socket::SOCK_STREAM(),
      Socket::PF_UNSPEC()) or return 0;
   my $pid = fork();
   if ( !defined $pid ) {
      close $reader;
      close $writer;
      return 0;
   }
   if ( $pid == 0 ) {
      my $rc = 1;
      eval {
         close $writer;
         $SIG{INT}  = 'IGNORE';
         $SIG{HUP}  = 'IGNORE';
         $SIG{QUIT} = 'IGNORE';
         $SIG{PIPE} = 'IGNORE';
         # A TERM sent to the whole process group (timeout, systemd) must
         # not kill the reporter before the tool says how the run ended.
         # It exits when the tool closes the socket, or is gone.
         $SIG{TERM} = 'IGNORE';
         $SIG{ALRM} = 'DEFAULT';
         $SIG{__DIE__}  = 'DEFAULT';
         $SIG{__WARN__} = 'DEFAULT';
         open STDIN, '<', '/dev/null';
         $PROGRAM_NAME = "$self->{tool} (PMM reporter)";
         $rc = $self->_child_loop($reader) ? 0 : 1;
      };
      if ( $EVAL_ERROR ) {
         warn "PMM: reporter error: $EVAL_ERROR";
      }
      POSIX::_exit($rc);
   }
   close $reader;
   $writer->autoflush(1);
   $self->{writer}    = $writer;
   $self->{child_pid} = $pid;
   PTDEBUG && _d('PMM reporter child', $pid);
   return 1;
}

sub _child_loop {
   my ( $self, $reader ) = @_;
   my $s   = $self->{state};
   my $hb  = $self->{heartbeat};
   my $min = $self->_min_interval();
   $self->_push_live();
   my $last  = Time::HiRes::time();
   my $next  = $last + $hb;   # next heartbeat
   my $dirty = 0;             # a throttled change is waiting to be sent
   my $buf   = '';
   while ( !$s->{ended} ) {
      my $now  = Time::HiRes::time();
      my $due  = $dirty && $last + $min < $next ? $last + $min : $next;
      if ( $now >= $due ) {
         $self->_push_live();
         $last  = Time::HiRes::time();
         $next  = $last + $hb;
         $dirty = 0;
         next;
      }
      my $want_read = '';
      vec($want_read, fileno($reader), 1) = 1;
      my $n = select(my $can_read = $want_read, undef, undef, $due - $now);
      if ( $n < 0 ) {
         next if $OS_ERROR == POSIX::EINTR();
         $self->_apply_line($self->_gone_line());
         last;
      }
      next if $n == 0;
      my $chunk;
      my $got = sysread($reader, $chunk, 65536);
      if ( !defined $got ) {
         next if $OS_ERROR == POSIX::EINTR();
         $got = 0;
      }
      if ( !$got ) {
         # The tool is gone without saying how it ended: it was killed.
         $self->_apply_line($self->_gone_line());
         last;
      }
      $buf .= $chunk;
      my $change = 0;
      while ( $buf =~ s/\A([^\n]*)\n// ) {
         my $c = $self->_apply_line($1);
         $change = $c if $c && ($change == 0 || $c < $change);
      }
      next if !$change || $s->{ended};
      if ( $change == 1 || Time::HiRes::time() >= $last + $min ) {
         $self->_push_live();
         $last  = Time::HiRes::time();
         $next  = $last + $hb;
         $dirty = 0;
      }
      else {
         $dirty = 1;
      }
   }
   return $self->_push_final();
}

# Wait up to $secs for the child.  Returns true if it exited 0, false if
# it exited non-zero or was killed (then child_signal is the signal), undef
# if it is still running.
sub _wait_child {
   my ( $self, $secs ) = @_;
   my $pid = $self->{child_pid};
   return 1 unless $pid;
   local $?;
   my $deadline = Time::HiRes::time() + $secs;
   while ( 1 ) {
      my $r = waitpid($pid, POSIX::WNOHANG());
      if ( $r == $pid || $r == -1 ) {
         delete $self->{child_pid};
         $self->{child_signal} = $r == $pid ? $? & 127 : 0;
         return $r == $pid && $? == 0 ? 1 : 0;
      }
      return undef if Time::HiRes::time() >= $deadline;
      Time::HiRes::sleep(0.05);
   }
}

sub _reason {
   my ( $res ) = @_;
   return 'no response' unless $res;
   if ( ($res->{status} || 0) == 599 ) {
      my $msg = $res->{content} || $res->{reason} || 'error';
      $msg =~ s/\s+at \S+ line \d+.*//s;
      $msg =~ s/\s+$//;
      return $msg;
   }
   return "HTTP " . ($res->{status} || '?') . ' ' . ($res->{reason} || '');
}

sub _number {
   my ( $v ) = @_;
   return 0 unless defined $v && $v =~ m/^-?(?:\d+\.?\d*|\.\d+)(?:[eE][-+]?\d+)?$/;
   return $v =~ m/^-?\d+$/ ? $v : sprintf('%.3f', $v);
}

sub _duration {
   my ( $secs ) = @_;
   $secs = 0 unless defined $secs && $secs > 0;
   $secs = int($secs + 0.5);
   my $h = int($secs / 3600);
   my $m = int(($secs % 3600) / 60);
   my $s = $secs % 60;
   return $h ? sprintf('%dh%02dm%02ds', $h, $m, $s)
        : $m ? sprintf('%dm%02ds', $m, $s)
        :      "${s}s";
}

sub _os_user {
   return $ENV{SUDO_USER} if $ENV{SUDO_USER};
   my $name = eval { scalar getpwuid($REAL_USER_ID) };
   return $name || $ENV{USER} || $ENV{LOGNAME} || 'unknown';
}

sub _make_run_id {
   my ( $time ) = @_;
   return POSIX::strftime('%Y%m%dT%H%M%SZ', gmtime(int $time)) . "-$PID";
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
# End PMMReporter package
# ###########################################################################
