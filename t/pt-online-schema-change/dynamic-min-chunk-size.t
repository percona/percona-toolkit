#!/usr/bin/env perl

BEGIN {
   die "The PERCONA_TOOLKIT_BRANCH environment variable is not set.\n"
      unless $ENV{PERCONA_TOOLKIT_BRANCH} && -d $ENV{PERCONA_TOOLKIT_BRANCH};
   unshift @INC, "$ENV{PERCONA_TOOLKIT_BRANCH}/lib";
};

use strict;
use warnings FATAL => 'all';
use English qw(-no_match_vars);
use Test::More;

use Data::Dumper;
use PerconaTest;
use Sandbox;

require "$trunk/bin/pt-online-schema-change";

my $dp = new DSNParser(opts=>$dsn_opts);
my $sb = new Sandbox(basedir => '/tmp', DSNParser => $dp);
my $master_dbh = $sb->get_dbh_for('master');

if ( !$master_dbh ) {
   plan skip_all => 'Cannot connect to sandbox master';
}

my $master_dsn = $sb->dsn_for('master');

# The sandbox servers run with lock_wait_timeout=3 and it's not dynamic
# so we need to specify --set-vars innodb_lock_wait_timeout=3 else the
# tool will die.
my @args = (qw(--set-vars innodb_lock_wait_timeout=3));
my $output;
my $exit_status;

my $sample   = "t/pt-online-schema-change/samples/dynamic-min-chunk-size.sql";
# Must be bigger than --chunk-size * --chunk-size-limit (1000 * 4.0 by
# default), otherwise the tool copies the whole table in one chunk.  With
# more rows, the first chunk is 1000 rows and the tool adjusts the chunk
# size for the next ones.
my $num_rows = 8192;

my $slow_warning = qr/Rows are copying very slowly/;
my $min_warning  = qr/is less than --dynamic-min-chunk-size/;

# Do not pass --chunk-size: it disables dynamic chunk sizing, and
# --dynamic-min-chunk-size is only used by dynamic chunk sizing.
sub run_osc {
   my (@extra_args) = @_;
   $sb->load_file('master', $sample);
   return osc(@extra_args);
}

# Same as run_osc() but does not reload the sample table.
sub osc {
   my (@extra_args) = @_;
   return full_output(
      sub { pt_online_schema_change::main(@args,
               "$master_dsn,D=test,t=min_chunk",
               '--execute',
               '--alter', 'ENGINE=InnoDB',
               @extra_args,
            ),
      },
      stderr => 1,
   );
}

sub rows_copied {
   my ($test_name) = @_;
   my ($cnt) = $master_dbh->selectrow_array(
      'SELECT COUNT(*) FROM test.min_chunk');
   is(
      $cnt,
      $num_rows,
      "$test_name: all rows copied",
   );
}

# #############################################################################
# --dynamic-min-chunk-size must be >= 1
# #############################################################################

($output, $exit_status) = run_osc('--dynamic-min-chunk-size', 0);

isnt(
   $exit_status,
   0,
   '--dynamic-min-chunk-size 0: exit status != 0',
) or diag($output);

like(
   $output,
   qr/The value passed for --dynamic-min-chunk-size is less than 1/,
   '--dynamic-min-chunk-size 0: error message',
) or diag($output);

# #############################################################################
# Default --dynamic-min-chunk-size (1) and --chunk-time: no warnings.
# #############################################################################

($output, $exit_status) = run_osc();

is(
   $exit_status,
   0,
   'Default --dynamic-min-chunk-size: exit status 0',
) or diag($output);

like(
   $output,
   qr/Minimum chunk size is 1\b/,
   'Default --dynamic-min-chunk-size: minimum chunk size is 1',
) or diag($output);

unlike(
   $output,
   $slow_warning,
   'Default --dynamic-min-chunk-size: no slow copy warning',
) or diag($output);

unlike(
   $output,
   $min_warning,
   'Default --dynamic-min-chunk-size: no minimum chunk size warning',
) or diag($output);

rows_copied('Default --dynamic-min-chunk-size');

# #############################################################################
# Very large --dynamic-min-chunk-size: the calculated chunk size is >= 1 but
# less than the minimum. The copy is not slow, so the tool must not say so;
# it must warn that the user-defined minimum overrides --chunk-time instead.
# #############################################################################

($output, $exit_status) = run_osc(
   '--dynamic-min-chunk-size', 100_000_000,
);

is(
   $exit_status,
   0,
   'Large --dynamic-min-chunk-size: exit status 0',
) or diag($output);

like(
   $output,
   qr/Calculated chunk size \d+ is less than --dynamic-min-chunk-size 100000000, using 100000000/,
   'Large --dynamic-min-chunk-size: minimum chunk size warning',
) or diag($output);

unlike(
   $output,
   $slow_warning,
   'Large --dynamic-min-chunk-size: no slow copy warning',
) or diag($output);

my @min_warnings = $output =~ m/$min_warning/g;
is(
   scalar @min_warnings,
   1,
   'Large --dynamic-min-chunk-size: warning printed once per table',
) or diag($output);

rows_copied('Large --dynamic-min-chunk-size');

# #############################################################################
# Tiny --chunk-time: the calculated chunk size is < 1, so the copy is really
# slow. Only the slow copy warning must be printed, with the size that is
# actually used.
# #############################################################################

($output, $exit_status) = run_osc(
   '--chunk-time',             0.000001,
   '--dynamic-min-chunk-size', 50,
);

is(
   $exit_status,
   0,
   'Tiny --chunk-time: exit status 0',
) or diag($output);

like(
   $output,
   qr/Rows are copying very slowly.  --chunk-size has been automatically reduced to 50\./,
   'Tiny --chunk-time: slow copy warning',
) or diag($output);

unlike(
   $output,
   $min_warning,
   'Tiny --chunk-time: no minimum chunk size warning',
) or diag($output);

my @slow_warnings = $output =~ m/$slow_warning/g;
is(
   scalar @slow_warnings,
   1,
   'Tiny --chunk-time: warning printed once per table',
) or diag($output);

rows_copied('Tiny --chunk-time');

# #############################################################################
# The last chunk is smaller than --dynamic-min-chunk-size.
#
# Tiny --chunk-time makes the calculated chunk size < 1, so every chunk after
# the first one is --dynamic-min-chunk-size rows. The first chunk uses the
# default --chunk-size 1000, and the remaining 7192 rows are copied in 14
# chunks of 500 rows and a last chunk of 192 rows. The last chunk must not be
# skipped, and the tool must copy exactly the rows of the original table.
# #############################################################################

my $last_chunk_min = 500;
my $expected_chunks = 1 + int(($num_rows - 1000 + $last_chunk_min - 1) / $last_chunk_min);
my $last_chunk_rows = ($num_rows - 1000) % $last_chunk_min;

$sb->load_file('master', $sample);

my $rows_sql  = 'SELECT id, s, g FROM test.min_chunk ORDER BY id';
my $orig_rows = $master_dbh->selectall_arrayref($rows_sql);

# Count the copy statements in the general log to check how many chunks
# the tool copied.
my ($orig_log_output) = $master_dbh->selectrow_array('SELECT @@GLOBAL.log_output');
my ($orig_general_log) = $master_dbh->selectrow_array('SELECT @@GLOBAL.general_log');
$master_dbh->do('SET GLOBAL general_log = OFF');
$master_dbh->do('TRUNCATE TABLE mysql.general_log');
$master_dbh->do("SET GLOBAL log_output = 'TABLE'");
$master_dbh->do('SET GLOBAL general_log = ON');

($output, $exit_status) = osc(
   '--chunk-time',             0.000001,
   '--dynamic-min-chunk-size', $last_chunk_min,
);

$master_dbh->do('SET GLOBAL general_log = OFF');
my ($copy_chunks) = $master_dbh->selectrow_array(
   "SELECT COUNT(*) FROM mysql.general_log "
   . "WHERE command_type = 'Query' "
   . "AND CONVERT(argument USING utf8mb4) LIKE 'INSERT LOW_PRIORITY IGNORE INTO `test`.`\\_min\\_chunk\\_new`%'");
$master_dbh->do('TRUNCATE TABLE mysql.general_log');
$master_dbh->do("SET GLOBAL log_output = '$orig_log_output'");
$master_dbh->do("SET GLOBAL general_log = $orig_general_log");

ok(
   $last_chunk_rows > 0 && $last_chunk_rows < $last_chunk_min,
   "Last chunk: test data makes the last chunk ($last_chunk_rows rows) "
   . "smaller than --dynamic-min-chunk-size $last_chunk_min",
);

is(
   $exit_status,
   0,
   'Last chunk: exit status 0',
) or diag($output);

is(
   $copy_chunks,
   $expected_chunks,
   "Last chunk: rows copied in $expected_chunks chunks",
) or diag($output);

# After the swap test.min_chunk is the new table, so compare it with the
# rows of the original table read before the tool ran.
my $new_rows = $master_dbh->selectall_arrayref($rows_sql);

is(
   scalar @$new_rows,
   $num_rows,
   "Last chunk: all $num_rows rows copied",
);

# The last chunk copies the rows with the biggest ids.
is_deeply(
   [ @{$new_rows}[-$last_chunk_rows .. -1] ],
   [ @{$orig_rows}[-$last_chunk_rows .. -1] ],
   "Last chunk: the $last_chunk_rows rows of the last chunk copied",
);

is_deeply(
   $new_rows,
   $orig_rows,
   'Last chunk: new table has the same rows as the original table',
);

# #############################################################################
# Done.
# #############################################################################
$sb->wipe_clean($master_dbh);
ok($sb->ok(), "Sandbox servers") or BAIL_OUT(__FILE__ . " broke the sandbox");
done_testing;
