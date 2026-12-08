#!/usr/bin/env perl

# How stalk() counts the values the triggers print: numbers, empty values and
# values that are not numbers.  Uses the fake commands; FAKE_STATUS_VALUE is
# what the serverStatus trigger checks print.  No MongoDB server.

BEGIN {
   die "The PERCONA_TOOLKIT_BRANCH environment variable is not set.\n"
      unless $ENV{PERCONA_TOOLKIT_BRANCH} && -d $ENV{PERCONA_TOOLKIT_BRANCH};
   unshift @INC, "$ENV{PERCONA_TOOLKIT_BRANCH}/lib",
                 "$ENV{PERCONA_TOOLKIT_BRANCH}/t/pt-mongodb-stalk/lib";
};

use strict;
use warnings FATAL => 'all';
use English qw(-no_match_vars);
use Test::More;

use PerconaTest;
use PtMongodbStalkTest;

use_fake_commands();

my $run = 0;

# Stalk without collecting, until the first check is logged.
sub first_check {
   my ($value, @args) = @_;
   $run++;
   local $ENV{FAKE_STATUS_VALUE} = $value;
   return run_capture_until(
      qr/Check results: /, 30,
      "bash", $tool,
      "--host", "localhost", "--port", "27017",
      "--no-collect", "--iterations", "1", "--sleep", "0", "--interval", "1",
      "--disk-pct-free", "1", "--verbose", "3",
      "--pid", "$tmpdir/stalk-$run.pid",
      @args,
   );
}

my $output;

# ###########################################################################
# writewait: a failed check is an empty value, as for the other triggers.
# ###########################################################################

$output = first_check("", "--function", "writewait", "--threshold", "5");
like($output, qr/Detected value is empty/, "writewait: a failed check is reported as empty");
like($output, qr/Check results: writewait=, matched=no/, "writewait: a failed check is not 0");

$output = first_check("7", "--function", "writewait", "--threshold", "5");
like($output, qr/Check results: writewait=7, matched=yes/, "writewait: a number is compared");

done_testing;
