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
# Must be bigger than the default --chunk-size (1000), so the tool copies
# more than one chunk and adjusts the chunk size after the first one.
my $num_rows = 2048;

my $slow_warning = qr/Rows are copying very slowly/;
my $min_warning  = qr/is less than --dynamic-min-chunk-size/;

# Do not pass --chunk-size: it disables dynamic chunk sizing, and
# --dynamic-min-chunk-size is only used by dynamic chunk sizing.
sub run_osc {
   my (@extra_args) = @_;
   $sb->load_file('master', $sample);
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
# Done.
# #############################################################################
$sb->wipe_clean($master_dbh);
ok($sb->ok(), "Sandbox servers") or BAIL_OUT(__FILE__ . " broke the sandbox");
done_testing;
