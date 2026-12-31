#!/usr/bin/perl

BEGIN {
   die "The PERCONA_TOOLKIT_BRANCH environment variable is not set.\n"
      unless $ENV{PERCONA_TOOLKIT_BRANCH} && -d $ENV{PERCONA_TOOLKIT_BRANCH};
   unshift @INC, "$ENV{PERCONA_TOOLKIT_BRANCH}/lib";
};

use strict;
use warnings FATAL => 'all';
use English qw(-no_match_vars);
use Test::More;

use PerconaTest;
use RowBinaryLogParser;

my $sample = "$trunk/t/lib/samples/binlogs";

# Parse a file or a string (scalar ref).  Returns events, warnings, the number
# of times oktorun was called, and the file position after each event.
sub parse {
   my ( $input, $p, $offset ) = @_;
   $p ||= RowBinaryLogParser->new();
   open my $fh, '<', $input or die "Cannot open $input: $OS_ERROR";
   seek $fh, $offset, 0 if $offset;
   my ($done, @events, @warnings, @tells) = (0);
   local $SIG{__WARN__} = sub { push @warnings, @_ };
   while ( my $e = $p->parse_event(
      next_event => sub { return <$fh>; },
      tell       => sub { return tell $fh; },
      oktorun    => sub { $done++ },
   ) ) {
      push @events, $e;
      push @tells, tell $fh;
   }
   close $fh;
   return \@events, \@warnings, $done, \@tells;
}

# [arg, rows] of the events which are not DDL.
sub dml {
   my ( $events ) = @_;
   return [
      # The server changes LOAD DATA, including to a temporary file name.
      map  { [ $_->{arg} =~ m/^(LOAD DATA) LOCAL INFILE/ ? $1 : $_->{arg}, $_->{Rows_affected} ] }
      grep { $_->{arg} !~ m/^(?:create|drop)/i } @$events
   ];
}

# Like --resume: start after each event with a new parser.  Returns the number
# of times that the events were not the same.
sub bad_resumes {
   my ( $file ) = @_;
   my ($all, undef, undef, $tells) = parse($file);
   my $bad = 0;
   foreach my $i ( 0..$#$all-1 ) {
      # Known limit: events from one statement are returned one by one, but
      # they were read at once, so it is not possible to start between them.
      next if $tells->[$i] == $tells->[$i+1];
      my ($rest) = parse($file, undef, $tells->[$i]);
      # The first event has lost its offset, so it may still be escaped.
      my @got  = map { $_->{arg} } @$rest[1..$#$rest];
      my @want = map { $_->{arg} } @$all[$i+2..$#$all];
      $bad++ unless "@got" eq "@want";
   }
   return $bad;
}

sub slurp {
   my ( $file ) = @_;
   open my $fh, '<', $file or die "Cannot open $file: $OS_ERROR";
   local $INPUT_RECORD_SEPARATOR = undef;
   return scalar <$fh>;
}

my $hdr = "#261226 19:52:35 server id 1  end_log_pos %d CRC32 0x621117ca \t%s\n";
sub ev {
   my ( $pos, $type, $body ) = @_;
   return "# at $pos\n" . sprintf($hdr, $pos + 50, $type)
      . (defined $body ? $body : '');
}
my $start = "DELIMITER /*!*/;\n";
my $map   = ev(100, "Table_map: `d`.`t` mapped to number 9");
my $end   = "flags: STMT_END_F";

# #############################################################################
# Real logs from the LTS versions of Percona Server, with
# binlog_row_event_max_size=256.  Both were given the same statements.
# #############################################################################
my $by_table = [
   [ 'INSERT INTO `shop`.`orders`', 5 ],  # five Write_rows events
   [ 'UPDATE `shop`.`orders`',      2 ],
   [ 'INSERT INTO `shop`.`audit`',  2 ],  # trigger
   [ 'INSERT INTO `shop`.`items`',  2 ],
   [ 'UPDATE `shop`.`items`',       1 ],
   [ 'DELETE FROM `shop`.`orders`', 1 ],
   [ 'DELETE FROM `shop`.`orders`', 1 ],
   [ "update orders set status='sbr' where id=3", undef ],
   ([ 'INSERT INTO `shop`.`items`', 1 ]) x 6,
   [ 'delete from audit where sleep(1)=0 and id=1', undef ],
   [ 'LOAD DATA', undef ],
];
my $x        = "(repeat('x',100))";
my $original = [
   [ "insert into orders(status) values " . join(',', ($x) x 5), 5 ],
   [ "update orders set status='paid' where id<=2", 4 ],  # 2 by trigger
   [ "insert into items values(1,'a;\\n# at 123\\n### DELETE FROM `x`.`y`'),(2,'b')", 2 ],
   [ "update items set v='z'\n where id=1", 1 ],
   [ "delete from orders where id=5", 1 ],
   [ "delete from orders where id=4", 1 ],
   [ "update orders set status='sbr' where id=3", undef ],
   [ "insert into items values(101,'it\\'s a; #x')", 1 ],
   [ "insert into items values(102,'who\\'s\tb\\\\')", 1 ],
   [ "insert into items\r\nvalues(103,'c')", 1 ],
   [ "insert into items values(104,'d') on duplicate key update v='d'", 1 ],
   # 105 was rolled back to a savepoint, so it is not in the log.
   [ "insert into items values(106,'f')", 1 ],
   [ "insert into items values(107,'g')", 1 ],  # XA
   [ 'delete from audit where sleep(1)=0 and id=1', undef ],
   [ 'LOAD DATA', undef ],
];

my ($e, $w, $done);
foreach my $version (qw(8.4 9.7)) {
   my $file = "$sample/binlog-row-$version";
   my $text = slurp("$file-v.txt");

   ($e, $w, $done) = parse("$file-v.txt");
   is_deeply(
      dml($e),
      $by_table,
      "$version: one event per statement, operation and table"
   );
   is_deeply(
      $w,
      [],
      "$version: no warnings"
   );
   is(
      $done,
      1,
      "$version: oktorun called at end of input"
   );
   is(
      scalar(grep { $_->{arg} =~ m/^(?:BEGIN|COMMIT|ROLLBACK|SAVEPOINT|XA|SET)\b/ } @$e),
      0,
      "$version: no SET or transaction statements"
   );

   my $rows   = 0;
   $rows     += $_->{Rows_affected} || 0 foreach @$e;
   my $images = () = $text =~ m/^### (?:INSERT INTO|UPDATE|DELETE FROM) /mg;
   is(
      $rows,
      $images,
      "$version: all $images rows are counted"
   );

   my ($update) = grep { $_->{arg} eq 'UPDATE `shop`.`items`' } @$e;
   like(
      substr($text, $update->{pos_in_log}),
      qr/\A#\d{6} .*Table_map: `shop`.`items`/,
      "$version: pos_in_log is the first header of the statement"
   );
   is(
      $update->{db},
      'shop',
      "$version: db"
   );
   is(
      $update->{cmd},
      'Query',
      "$version: cmd"
   );
   is(
      $update->{Query_time},
      0,
      "$version: Query_time is faked"
   );
   like(
      $update->{Thread_id},
      qr/^\d+$/,
      "$version: Thread_id is from BEGIN"
   );

   # If row events had no time but other statements did, pt-query-digest would
   # not report the former: they are 0% of the total.
   my ($slow) = grep { $_->{arg} =~ m/sleep/ } @$e;
   is(
      $slow->{Query_time},
      0,
      "$version: statement event has no Query_time"
   );
   cmp_ok(
      $slow->{Stmt_time},
      '>=',
      1,
      "$version: statement event has Stmt_time"
   );
   is(
      (grep { $_->{arg} =~ m/^update orders/ } @$e)[-1]->{db},
      'shop',
      "$version: statement event has the db of the last USE"
   );
   is(
      bad_resumes("$file-v.txt"),
      0,
      "$version: can start after any event"
   );
}

# The same without decoded rows, like mysqlbinlog without --verbose.
(my $no_rows = slurp("$sample/binlog-row-9.7-v.txt")) =~ s/^###.*\n//mg;
($e, $w) = parse(\$no_rows);
is_deeply(
   dml($e),
   [ map { [ $_->[0], undef ] } @$by_table ],
   'Rows not decoded: same events but no row counts'
);
is(
   scalar @$w,
   1,
   'Rows not decoded: warns once'
);
like(
   $w->[0],
   qr/mysqlbinlog --verbose/,
   'Rows not decoded: warning says what to do'
);

# With binlog_rows_query_log_events the original SQL is in the log.
foreach my $version (qw(8.4 9.7)) {
   my $file = "$sample/binlog-row-$version-vv.txt";
   ($e, $w) = parse($file);
   is_deeply(
      dml($e),
      $original,
      "$version: original SQL, one event per statement"
   );
   is_deeply(
      $w,
      [],
      "$version: no warnings with original SQL"
   );
   is(
      bad_resumes($file),
      0,
      "$version: can start after any event with original SQL"
   );
}

# In compressed transactions the size of the SQL is not known.
($e, $w) = parse("$sample/binlog-row-9.7-compressed-vv.txt");
is(
   scalar @{dml($e)},
   scalar @$original,
   'Compressed with original SQL: all statements'
);
is(
   scalar @$w,
   1,
   'Compressed with original SQL: warns once'
);
like(
   $w->[0],
   qr/Cannot tell if mysqlbinlog escaped/,
   'Compressed: warning says why'
);

# The same parser is used for all files.
my $p = RowBinaryLogParser->new();
parse("$sample/binlog-row-8.4-v.txt", $p);
($e, undef, $done) = parse("$sample/binlog-row-8.4-v.txt", $p);
is_deeply(
   dml($e),
   $by_table,
   'Second file'
);
is(
   $e->[-1]->{pos_in_log},
   (parse("$sample/binlog-row-8.4-v.txt"))[0]->[-1]->{pos_in_log},
   'Second file has its own positions'
);

# Statement-based logs work, too.
($e, $w) = parse("$sample/binlog011.txt");
ok(
   @$e > 10,
   'Parses a statement-based log'
);
is_deeply(
   $w,
   [],
   'No warnings for a statement-based log'
);

# #############################################################################
# Misleading, damaged and unusual input.
# #############################################################################
my $sql = "insert into t values ('a\nat 999\n"
   . sprintf($hdr, 5, 'Xid = 1') . "### DELETE FROM `x`.`y`\n\n/*!*/;\n')";
(my $commented = $sql) =~ s/^/# /mg;
my $log = $start . ev(50, 'Rows_query', "$commented\n") . $map
   . ev(150, "Write_rows: table id 9 $end", "### INSERT INTO `d`.`t`\n### SET\n###   \@1=1\n")
   . ev(200, 'Xid = 7', "COMMIT/*!*/;\n");
($e, $w) = parse(\$log);
is_deeply(
   dml($e),
   [ [ $sql, 1 ] ],
   'Original SQL which looks like binlog events'
);
is(
   $e->[0]->{offset},
   50,
   'Offset is not taken from the SQL'
);

$sql = "insert into t values ('\n# at 5\n" . sprintf($hdr, 5, "Write_rows: table id 9 $end")
   . "### INSERT INTO `d`.`t`\n')";
$log = $start . ev(50, "Query\tthread_id=1\texec_time=3\terror_code=0",
   "SET TIMESTAMP=1/*!*/;\n$sql\n/*!*/;\n");
($e, $w) = parse(\$log);
is_deeply(
   dml($e),
   [ [ $sql, undef ] ],
   'Statement which looks like row events'
);
is(
   $e->[0]->{Stmt_time},
   3,
   'Statement event has Stmt_time'
);

$log = $start . $map . ev(150, 'Update_rows: table id 9', "### UPDATE `d`.`t`\n");
($e, $w) = parse(\$log);
is_deeply(
   dml($e),
   [ [ 'UPDATE `d`.`t`', 1 ] ],
   'Truncated in a row-based statement'
);
like(
   $w->[0],
   qr/offset 100 is incomplete/,
   'Truncated: warns'
);

$log = $start . ev(50, "Query\tthread_id=1\texec_time=3\terror_code=0", "delete from t whe");
($e, $w) = parse(\$log);
is_deeply(
   $e,
   [],
   'Truncated in SQL: no event'
);
like(
   $w->[0],
   qr/ends inside a SQL statement/,
   'Truncated in SQL: warns'
);

$log = $start . $map . ev(150, "Update_rows_partial: table id 9 $end", "### UPDATE `d`.`t`\n")
   . ev(200, 'Some_future_event: x', "FOO/*!*/;\n")
   . ev(250, "Table_map: `a``b`.`c.d` mapped to number 10")
   . ev(300, "Delete_rows: table id 10 $end", "### DELETE FROM `a``b`.`c.d`\n");
($e, $w) = parse(\$log);
is_deeply(
   dml($e),
   [ [ 'UPDATE `d`.`t`', 1 ], [ 'DELETE FROM `a``b`.`c.d`', 1 ] ],
   'Partial JSON update, unknown event and quoted identifiers'
);
is(
   $e->[1]->{db},
   'a`b',
   'Quoted db'
);
is_deeply(
   $w,
   [],
   'No warnings'
);

# MariaDB's names if log_bin_compress is enabled.
$log = $start . ev(50, "Query_compressed\tthread_id=1\texec_time=3\terror_code=0",
      "drop table t9\n/*!*/;\n")
   . $map . ev(150, 'Write_compressed_rows: table id 9', "### INSERT INTO `d`.`t`\n")
   . ev(200, "Write_compressed_rows_v1: table id 9 $end", "### INSERT INTO `d`.`t`\n")
   . $map . ev(300, "Delete_compressed_rows: table id 9 $end", "### DELETE FROM `d`.`t`\n");
($e, $w) = parse(\$log);
is_deeply(
   [ map { [ $_->{arg}, $_->{Rows_affected} ] } @$e ],
   [ [ 'drop table t9', undef ], [ 'INSERT INTO `d`.`t`', 2 ], [ 'DELETE FROM `d`.`t`', 1 ] ],
   'MariaDB compressed events'
);
is_deeply(
   $w,
   [],
   'MariaDB compressed events: no warnings'
);

# An event which has decoded rows but an unknown name must not be ignored.
$log = $start . $map . ev(150, "Upsert_rows: table id 9 $end", "### INSERT INTO `d`.`t`\n");
($e, $w) = parse(\$log);
like(
   $w->[0],
   qr/Unknown row event type Upsert_rows/,
   'Unknown row event: warns'
);

# mysqlbinlog 8.4 does not print blank lines, so the SQL is shorter than its
# event.  mysqlbinlog 9 only makes it longer, so this is not escaped.
$sql = "insert into t values ('a\\\\\\\\ b\n\nc')";
$log = $start . "# at 50\n#261226 19:52:35 server id 1  end_log_pos "
   . (50 + 20 + 4 + length $sql) . " CRC32 0x621117ca \tRows_query\n"
   . "# insert into t values ('a\\\\\\\\ b\n# c')\n" . $map
   . ev(150, "Write_rows: table id 9 $end", "### INSERT INTO `d`.`t`\n");
($e, $w) = parse(\$log);
is(
   $e->[0]->{arg},
   "insert into t values ('a\\\\\\\\ b\nc')",
   'mysqlbinlog 8.4: SQL with a blank line'
);
is_deeply(
   $w,
   [],
   'mysqlbinlog 8.4: no warning'
);

$log = $start . ev(50, 'Rows_query', "# update t\n") . $map
   . ev(150, 'Xid = 7', "COMMIT/*!*/;\n");
($e, $w) = parse(\$log);
is_deeply(
   [ $e, $w ],
   [ [], [] ],
   'Statement without row events'
);

$log = '';
($e, $w, $done) = parse(\$log);
is_deeply(
   [ $e, $w, $done ],
   [ [], [], 1 ],
   'Empty input'
);

# #############################################################################
# Done.
# #############################################################################
done_testing;
