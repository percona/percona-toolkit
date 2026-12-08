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

# A real mongosh, or node, to run the tool's JavaScript; found before the fake
# commands come first in PATH.
my ($js_runner) = grep { -x $_ }
   map { my $dir = $_; map { "$dir/$_" } qw(mongosh node) }
   split /:/, $ENV{PATH};

use_fake_commands();

my $run = 0;

# Stalk without collecting, until the first check is logged.  $value is what
# the serverStatus trigger checks print.
sub first_check {
   my ($value, @args) = @_;
   $run++;
   # undef: the fake mongosh's usual answers.
   local $ENV{FAKE_STATUS_VALUE} = $value if defined $value;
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

# ###########################################################################
# Values that are not numbers do not match: awk would compare them as strings.
# ###########################################################################

for my $value ( 'PRIMARY', 'true', 'false', '{"a":1}', 'abc 99', '1.2.3' ) {
   $output = first_check($value, "--variable", "repl.x", "--threshold", "25", "--cycles", "1");
   like($output, qr/Detected value is not a number: \Q$value\E\n/,
      "not a number: '$value' is reported");
   like($output, qr/Check results: status\(repl\.x\)=\Q$value\E, matched=no, cycles_true=0/,
      "not a number: '$value' does not match");
}

# More than one line, e.g. a mongosh warning before the value: no arithmetic
# error from bash.
$output = first_check('Warning: something\n30', "--threshold", "25", "--cycles", "1");
like($output, qr/Detected value is not a number/, "two lines are not a number");
unlike($output, qr/syntax error/, "two lines do not give a bash syntax error");

for my $value ( '30', '25.5', '-1', '1e3', '2.5E+1' ) {
   $output = first_check($value, "--threshold", "25", "--cycles", "1");
   unlike($output, qr/not a number/, "number: '$value' is a number");
}
$output = first_check('1e3', "--threshold", "25", "--cycles", "1");
like($output, qr/matched=yes/, "number: 1e3 is greater than 25");
$output = first_check('-1', "--threshold", "25", "--cycles", "1");
like($output, qr/matched=no/, "number: -1 is not greater than 25");

# ###########################################################################
# repllag
# ###########################################################################

# The lag from replSetGetStatus documents, with the tool's JavaScript.
SKIP: {
   skip "no mongosh or node to run the tool's JavaScript", 1 unless $js_runner;
   my $js = "$tmpdir/repl_lag.js";
   my $lib = `bash -c '. "\$1"; printf "%s\\n" "\$MONGO_JS_LIB"' sh $tool`;
   open my $fh, ">", $js or die "Cannot write $js: $OS_ERROR";
   print $fh $lib, <<'JS';
const t = (s) => new Date(Date.UTC(2026, 0, 1, 0, 0, s));
const cases = {
   'primary and two secondaries': {members: [
      {_id: 0, stateStr: 'PRIMARY',   optimeDate: t(100)},
      {_id: 1, stateStr: 'SECONDARY', optimeDate: t(90)},
      {_id: 2, stateStr: 'SECONDARY', optimeDate: t(70)}]},
   'no primary, election': {members: [
      {_id: 0, stateStr: 'SECONDARY', optimeDate: t(100)},
      {_id: 1, stateStr: 'SECONDARY', optimeDate: t(55)},
      {_id: 2, stateStr: '(not reachable/healthy)'}]},
   'arbiter and down member ignored': {members: [
      {_id: 0, stateStr: 'PRIMARY',   optimeDate: t(100)},
      {_id: 1, stateStr: 'ARBITER'},
      {_id: 2, stateStr: '(not reachable/healthy)', optimeDate: t(0)},
      {_id: 3, stateStr: 'SECONDARY', optimeDate: t(98)}]},
   'secondary ahead of primary': {members: [
      {_id: 0, stateStr: 'PRIMARY',   optimeDate: t(100)},
      {_id: 1, stateStr: 'SECONDARY', optimeDate: t(101)}]},
   'no optimes': {members: [{_id: 0, stateStr: 'STARTUP'}]},
   'no replica set': {ok: 0, errmsg: 'not running with --replSet'},
};
for (const name in cases) {
   console.log(name + ' => [' + __repl_lag(cases[name]) + ']');
}
JS
   close $fh;
   my @args = $js_runner =~ m{/mongosh$} ? ("--nodb", "--quiet", $js) : ($js);
   my $lags = `"$js_runner" @args 2>&1`;
   is($lags, <<'LAGS', "repllag: lag behind the primary, or the newest optime with no primary");
primary and two secondaries => [30]
no primary, election => [45]
arbiter and down member ignored => [2]
secondary ahead of primary => [0]
no optimes => []
no replica set => []
LAGS
}

# Not a replica set member: an error at start, not an empty value on every
# check.
{
   local $ENV{FAKE_REPLSET} = "false";
   my ($status, $out) = run_capture(
      "bash", $tool, "--host", "localhost", "--port", "27017",
      "--function", "repllag", "--no-collect", "--iterations", "1",
      "--pid", "$tmpdir/repllag.pid",
   );
   is($status, 1, "repllag outside a replica set: exits 1");
   like($out, qr/--function repllag needs a replica set member, but the server is not in a replica set/,
      "repllag outside a replica set: says why");
   unlike($out, qr/Check results:/, "repllag outside a replica set: no check is run");
}
$output = first_check(undef, "--function", "repllag", "--threshold", "5");
like($output, qr/Check results: repllag=/, "repllag in a replica set: checks run");

done_testing;
