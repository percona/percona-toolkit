#!/usr/bin/env perl

BEGIN {
   die "The PERCONA_TOOLKIT_BRANCH environment variable is not set.\n"
      unless $ENV{PERCONA_TOOLKIT_BRANCH} && -d $ENV{PERCONA_TOOLKIT_BRANCH};
   unshift @INC, "$ENV{PERCONA_TOOLKIT_BRANCH}/lib";
};

use strict;
use warnings FATAL => 'all';
use English qw(-no_match_vars);
use File::Temp qw(tempfile);
use IO::Handle;
use Test::More;

use PerconaTest;
require "$trunk/bin/pt-query-digest";

my @args   = ('--no-version-check', '--limit', '100%', '--report-format', 'query_report,profile');
my @row    = (@args, '--type', 'rowbinlog');
my $sample = "$trunk/t/lib/samples/binlogs";

foreach my $test (qw(binlog-row-9.7-v binlog-row-9.7-vv)) {
   ok(
      no_diff(
         sub { pt_query_digest::main(@row, "$sample/$test.txt") },
         "t/pt-query-digest/samples/$test.txt"
      ),
      "Analysis for $test",
   ) or diag($test_diff);
}

# #############################################################################
# By default the report is about rows, because row events have no time.
# #############################################################################
my @default = qw(--no-version-check --type rowbinlog);

sub report {
   my ( @report_args ) = @_;
   return output(
      sub { pt_query_digest::main(@default, @report_args) },
      stderr => 1,
   );
}

my $output = report("$sample/binlog-row-9.7-v.txt");
like(
   $output,
   qr/^# Rank Query ID +Rows +Calls +R\/Call +V\/M +Item$/m,
   'Profile has rows, not time'
);
like(
   $output,
   qr/^# +1 0x\S+ +8 +40\.0% +7 +1\.1 +0\.\d\d INSERT shop\.items$/m,
   'Rows, percent, calls and rows per call'
);
like(
   $output,
   qr/^# +2 .*INSERT shop\.orders$/m,
   'Default order is by rows'
);
like(
   $output,
   qr/^# Rows_affected distribution\n#     1 .*#\n#    10\n#   100\n#    1k\n#   10k\n#  100k\n#    1M\n#  10M\+\n/m,
   'Distribution of rows'
);
like(
   $output,
   qr/^# Query 1: .* QPS, \S+ rows\/s, ID/m,
   'Rows per second'
);
unlike(
   $output,
   qr/Exec time|Response time|Query_time distribution|concurrency/,
   'No empty times'
);
like(
   $output,
   qr/^# 9 events do not have Rows_affected and are not reported\. +Use --order-by Query_time:cnt/m,
   'Says how many events are not reported'
);

$output = report(qw(--order-by Query_time:cnt --limit 100%), "$sample/binlog-row-9.7-v.txt");
like(
   $output,
   qr/^# +\d+ 0x\S+ +- +1 +- +- +DROP DATABASE shop$/m,
   'Events without rows in the profile are not 0 rows'
);
unlike(
   $output,
   qr/are not reported/,
   'Nothing is left out if ordered by calls'
);
is(
   scalar(() = $output =~ m/^# Query \d+:/mg),
   15,
   'All queries are reported'
);

$output = report(qw(--limit 1), "$sample/binlog-row-9.7-v.txt");
like(
   $output,
   qr/^# MISC 0xMISC +12 +60\.0% +\d+ +\d\.\d +0\.0 <\d+ ITEMS>$/m,
   'MISC has rows'
);

$output = report(qw(--group-by tables), "$sample/binlog-row-9.7-v.txt");
like(
   $output,
   qr/^# +\d 0x +9 +45\.0% +10 +1\.1 .*shop\.items$/m,
   '--group-by tables'
);

$output = report('--group-by', 'fingerprint,tables', qw(--report-format profile), "$sample/binlog-row-9.7-v.txt");
is(
   scalar(() = $output =~ m/are not reported/g),
   2,
   'Every --group-by is ordered by rows'
);

$output = report(qw(--output json), "$sample/binlog-row-9.7-v.txt");
like(
   $output,
   qr/"Rows_affected":\{/,
   '--output json'
);
unlike(
   $output,
   qr/uninitialized/,
   '--output json: no warnings'
);

# The distribution chart counts batches of 1, 10, 100, etc. correctly.
my ($chart_fh, $chart_file) = tempfile(UNLINK => 1);
print { $chart_fh } "DELIMITER /*!*/;\n";
foreach my $n_rows ( 1, 9, 10, 100, 1000, 10_000 ) {
   print { $chart_fh }
      "# at 1\n#261226 21:00:00 server id 1  end_log_pos 5 CRC32 0x00000000 \tTable_map: `d`.`t` mapped to number 9\n",
      "# at 5\n#261226 21:00:00 server id 1  end_log_pos 9 CRC32 0x00000000 \tWrite_rows: table id 9 flags: STMT_END_F\n",
      "### INSERT INTO `d`.`t`\n" x $n_rows;
}
close $chart_fh;
$output = report($chart_file);
like(
   $output,
   qr/^#     1  (#+)\n#    10  (#+)\n#   100  \2\n#    1k  \2\n#   10k  \2\n#  100k\n/m,
   'Powers of ten are in the right bar'
);

# A log with no row events at all.
$output = report("$sample/binlog001.txt");
like(
   $output,
   qr/^# +1 0x\S+ +- /m,
   'Only statements: they are reported'
);
unlike(
   $output,
   qr/uninitialized/,
   'Only statements: no warnings'
);

# Rows are not decoded without mysqlbinlog --verbose.
my ($no_rows_fh, $no_rows_file) = tempfile(UNLINK => 1);
open my $sample_fh, '<', "$sample/binlog-row-9.7-v.txt" or die $OS_ERROR;
print { $no_rows_fh } grep { !m/^###/ } <$sample_fh>;
close $no_rows_fh;
$output = output(
   sub { pt_query_digest::main(@row, $no_rows_file) },
   stderr => 1,
);
like(
   $output,
   qr/mysqlbinlog --verbose/,
   'Warns if rows are not decoded'
);

$output = output(
   sub { pt_query_digest::main(@row, "$sample/raw_binlog.log") },
   stderr => 1,
);
like(
   $output,
   qr/must first be converted/,
   'Refuses to parse a raw binlog'
);

$output = output(
   sub { pt_query_digest::main(@args, '--type', 'binlog', "$sample/binlog-row-8.4-v.txt") },
   stderr => 1,
);
unlike(
   $output,
   qr/shop\.orders|Rows affecte/,
   '--type binlog still ignores row events'
);

# Read a log which grows, with --resume.
my $text     = do { local $INPUT_RECORD_SEPARATOR; open my $log, '<', "$sample/binlog-row-9.7-vv.txt" or die $OS_ERROR; <$log> };
my $half     = index($text, '# at', length($text) / 2);
my ($log_fh, $log_file) = tempfile(UNLINK => 1);
my (undef, $resume_file) = tempfile(UNLINK => 1);
my @queries;
$log_fh->autoflush(1);
foreach my $part ( substr($text, 0, $half), substr($text, $half), '' ) {
   print { $log_fh } $part;
   $output = output(
      sub { pt_query_digest::main(qw(--no-version-check --type rowbinlog --no-report --output slowlog),
         '--resume', $resume_file, $log_file) },
      stderr => 1,
   );
   push @queries, scalar(() = $output =~ m/^# Query_time/mg);
}
$output = output(
   sub { pt_query_digest::main(qw(--no-version-check --type rowbinlog --no-report --output slowlog), $log_file) },
);
my $all = () = $output =~ m/^# Query_time/mg;
ok(
   $queries[0] && $queries[1],
   'Resume: each part has events'
);
is(
   $queries[0] + $queries[1],
   $all,
   'Resume: every event is read once'
);
is(
   $queries[2],
   0,
   'Resume: nothing new'
);

# pt-upgrade executes what it parses, so it must never have this parser.
open my $fh, '<', "$trunk/bin/pt-upgrade" or die $OS_ERROR;
is(
   scalar(grep { m/RowBinaryLogParser/ } <$fh>),
   0,
   'pt-upgrade cannot parse row events'
);
close $fh;

# #############################################################################
# Done.
# #############################################################################
done_testing;
