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

# ###########################################################################
# --trigger-timeout and --trigger-timeout-match
# ###########################################################################

# A server that does not answer: each check is stopped after --trigger-timeout
# seconds and logged as a timeout, which does not match by default.
{
   local $ENV{FAKE_STATUS_BLOCK} = 30;
   my $start = time;
   $output = run_capture_until(
      qr/(?s:Check results: .*){2}/, 60,
      "bash", $tool, "--host", "localhost", "--port", "27017",
      "--trigger-timeout", "1", "--cycles", "2",
      "--no-collect", "--iterations", "1", "--sleep", "0", "--interval", "1",
      "--disk-pct-free", "1", "--verbose", "3", "--pid", "$tmpdir/timeout-1.pid",
   );
   my $elapsed = time - $start;
   like($output, qr/Trigger check timed out after 1 seconds\n/, "timeout: logged as a timeout");
   like($output, qr/Check results: status\(connections\.active\)=timeout, matched=no, cycles_true=0\n/,
      "timeout: does not match by default");
   unlike($output, qr/Detected value is empty/, "timeout: not reported as an empty value");
   unlike($output, qr/Collect 1 triggered/, "timeout: no collection by default");
   ok($elapsed < 15, "timeout: two checks take seconds, not the 30 the server hangs ($elapsed s)");
   like($output, qr/--trigger-timeout=1 --threshold=/, "--trigger-timeout is in the options logged");

   # --trigger-timeout-match: --cycles timeouts in a row trigger a collection.
   $output = run_capture_until(
      qr/Collect 1 triggered/, 60,
      "bash", $tool, "--host", "localhost", "--port", "27017",
      "--trigger-timeout", "1", "--trigger-timeout-match", "--cycles", "2",
      "--no-collect", "--iterations", "1", "--sleep", "0", "--interval", "1",
      "--disk-pct-free", "1", "--verbose", "3", "--pid", "$tmpdir/timeout-2.pid",
   );
   like($output, qr/timed out after 1 seconds; counted as a match \(--trigger-timeout-match\)/,
      "--trigger-timeout-match: logged");
   like($output, qr/Check results: status\(connections\.active\)=timeout, matched=yes, cycles_true=1\n/,
      "--trigger-timeout-match: the first timeout matches");
   like($output, qr/Check results: status\(connections\.active\)=timeout, matched=yes, cycles_true=2\n/,
      "--trigger-timeout-match: the second timeout matches");
   like($output, qr/Collect 1 triggered/, "--trigger-timeout-match: --cycles timeouts trigger a collection");
   like($output, qr/--trigger-timeout=1 --trigger-timeout-match --threshold=/,
      "--trigger-timeout-match is in the options logged");
}

# The trigger checks connect with the driver limits and send maxTimeMS; the
# other scripts (here the ping at start) do not.
sub trigger_script_with {
   my (@args) = @_;
   unlink $ENV{MONGOSH_LOG};
   first_check("5", @args);
   my @scripts = split /^(?=--nodb --quiet )/m, slurp_file($ENV{MONGOSH_LOG});
   my ($check) = grep { m/let __val = __doc;/ } @scripts;
   my ($ping)  = grep { m/ping: 1/ } @scripts;
   return ($check || '', $ping || '');
}
my ($check, $ping) = trigger_script_with("--trigger-timeout", "3");
like($check, qr{connect\('mongodb://localhost:27017/\?serverSelectionTimeoutMS=3000&connectTimeoutMS=3000'\)},
   "trigger check: driver limits of --trigger-timeout");
like($check, qr/serverStatus: 1, maxTimeMS: 3000\}/, "trigger check: maxTimeMS of --trigger-timeout");
unlike($ping, qr/TimeoutMS/, "other scripts: no driver limits");

($check) = trigger_script_with("--uri", "mongodb://localhost:27017/?serverSelectionTimeoutMS=500", "--trigger-timeout", "3");
like($check, qr{connect\('mongodb://localhost:27017/\?serverSelectionTimeoutMS=500&connectTimeoutMS=3000'\)},
   "trigger check: a limit set in --uri is kept");

($check) = trigger_script_with("--trigger-timeout", "0");
like($check, qr{connect\('mongodb://localhost:27017/'\)}, "--trigger-timeout 0: no driver limits");
like($check, qr/maxTimeMS: 0\}/, "--trigger-timeout 0: no maxTimeMS limit");

done_testing;
