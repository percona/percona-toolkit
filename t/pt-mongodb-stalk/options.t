#!/usr/bin/env perl

# The collection options taken from pt-stalk: --skip-collection,
# --mongodb-only, --system-only, --collect-gdb, --collect-strace,
# --collect-tcpdump and --notify-by-email.  Uses the fake commands; no MongoDB
# server.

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

my ($status, $output, $p);

# --skip-collection
($status, $output, $p) = collect_with("--skip-collection", "mongostat,metadata");
is($status, 0, "--skip-collection exits 0") or diag($output);
like($output, qr/Providing the MongoDB password on the command line is insecure/,
   "warns when the password is on the command line");
ok(!-e "$p-mongostat", "--skip-collection mongostat skips mongostat");
ok(-f "$p-mongotop",   "--skip-collection mongostat keeps mongotop");
unlike(slurp_file($ENV{MONGO_TOOLS_LOG}), qr/^mongostat/m, "mongostat is not run");
like(slurp_file($ENV{MONGOSH_LOG}), qr/^const P_SKIP = ',mongostat,metadata,';$/m,
   "--skip-collection is passed to the mongosh scripts");

# Each command of the time series has a time limit of one --sleep-collect.
like(slurp_file($ENV{MONGOSH_LOG}), qr/^const __maxTimeMS = P_INTERVAL \* 1000;$/m,
   "the time series commands are limited to one --sleep-collect");
like(slurp_file($ENV{MONGOSH_LOG}), qr/^const P_INTERVAL = 1;$/m, "P_INTERVAL is --sleep-collect");
my ($loop) = slurp_file($ENV{MONGOSH_LOG}) =~ m/^(const __maxTimeMS = .*?^\})$/ms;
my @cmds = ($loop || '') =~ m/__cmd\(\{((?:serverStatus|currentOp|replSetGetStatus)[^}]*)\}/g;
is(scalar @cmds, 3, "the time series runs serverStatus, currentOp and replSetGetStatus");
is_deeply([ grep { !/maxTimeMS: __maxTimeMS/ } @cmds ], [],
   "serverStatus, currentOp and replSetGetStatus have maxTimeMS");

# Skipping all of serverStatus, currentOp and replSetGetStatus: the mongosh
# collection loop is not started at all.
unlink $ENV{MONGOSH_LOG};
($status, $output, $p) = collect_with("--skip-collection", "serverstatus,currentop,replsetgetstatus");
is($status, 0, "--skip-collection of the whole time series exits 0") or diag($output);
unlike(slurp_file($ENV{MONGOSH_LOG}), qr/for \(let i = 0; i < P_COUNT/,
   "the mongosh collection loop is not started");

# Without the MongoDB Database Tools: mongostat and mongotop are not found,
# which <prefix>-output says, unless they are skipped.  PATH has the fake
# commands except those two, and the system directories.
SKIP: {
   skip "mongostat or mongotop is installed in /usr/bin or /bin", 6
      if grep { -x $_ } map { ("/usr/bin/$_", "/bin/$_") } qw(mongostat mongotop);
   my $no_tools = "$tmpdir/bin-no-mongo-tools";
   mkdir $no_tools;
   for my $file ( glob("$fakebin/*") ) {
      (my $name = $file) =~ s{.*/}{};
      next if $name eq 'mongostat' || $name eq 'mongotop';
      symlink $file, "$no_tools/$name" or die "Cannot symlink $file: $OS_ERROR";
   }
   local $ENV{PATH} = "$no_tools:/usr/bin:/bin:/usr/sbin:/sbin";

   ($status, $output, $p) = collect_with();
   is($status, 0, "no mongostat or mongotop: collection exits 0") or diag($output);
   my $out = slurp_file("$p-output");
   like($out, qr/Cannot find mongostat; not collecting it\./,
      "no mongostat: <prefix>-output says so");
   like($out, qr/Cannot find mongotop; not collecting it\./,
      "no mongotop: <prefix>-output says so");
   ok(-f "$p-serverstatus", "no mongostat or mongotop: the rest is collected");

   ($status, $output, $p) = collect_with("--skip-collection", "mongostat,mongotop");
   unlike(slurp_file("$p-output"), qr/Cannot find mongo(?:stat|top)/,
      "no mongostat or mongotop: no warning when they are skipped");
   is($status, 0, "no mongostat or mongotop, skipped: collection exits 0") or diag($output);
}

# Connected to a mongos: no mongotop, which needs the top command of a mongod.
{
   local $ENV{FAKE_MONGOS} = "true";
   unlink $ENV{MONGO_TOOLS_LOG};
   ($status, $output, $p) = collect_with();
   is($status, 0, "mongos: collection exits 0") or diag($output);
   ok(!-e "$p-mongotop", "mongos: no mongotop");
   ok(-f "$p-mongostat", "mongos: mongostat is collected");
   unlike(slurp_file($ENV{MONGO_TOOLS_LOG}), qr/^mongotop/m, "mongos: mongotop is not run");
   like(slurp_file("$p-output"), qr/Connected to a mongos; not collecting mongotop/,
      "mongos: <prefix>-output says why");
}
($status, $output, $p) = collect_with();
ok(-f "$p-mongotop", "mongod: mongotop is collected");
unlike(slurp_file("$p-output"), qr/Connected to a mongos/, "mongod: no mongos message");

# --mongodb-only: no system data except the free disk space.
($status, $output, $p) = collect_with("--mongodb-only");
is($status, 0, "--mongodb-only exits 0") or diag($output);
ok(-f "$p-serverstatus", "--mongodb-only collects MongoDB data");
ok(-f "$p-pmap",         "--mongodb-only collects the server's memory map");
ok(-f "$p-disk-space",   "--mongodb-only still checks the free disk space");
is_deeply([ grep { -e "$p-$_" } qw(vmstat iostat ps top df netstat sysctl lsof pidstat_mongod journal) ], [],
   "--mongodb-only collects no system data");

# --system-only with a trigger that does not use MongoDB: no mongosh at all.
unlink $ENV{MONGOSH_ARGS_LOG};
($status, $output, $p) = collect_with("--system-only", "--function", "cpu");
is($status, 0, "--system-only exits 0") or diag($output);
ok(!-e $ENV{MONGOSH_ARGS_LOG}, "--system-only --function cpu does not run mongosh");
ok(-f "$p-vmstat", "--system-only collects system data");
is_deeply([ grep { -e "$p-$_" } qw(serverstatus currentop hostinfo mongostat mongotop pmap) ], [],
   "--system-only collects no MongoDB data");

# --system-only --no-stalk (collect_with's default): no trigger at all, so
# no mongosh, even with the default --function status.
unlink $ENV{MONGOSH_ARGS_LOG};
($status, $output, $p) = collect_with("--system-only");
is($status, 0, "--system-only --no-stalk exits 0") or diag($output);
ok(!-e $ENV{MONGOSH_ARGS_LOG}, "--system-only --no-stalk does not run mongosh");
ok(-f "$p-vmstat", "--system-only --no-stalk collects system data");

# ... nor does it need mongosh to be installed.  PATH has the fake commands
# except mongosh, and the system directories.
SKIP: {
   skip "mongosh is installed in /usr/bin or /bin", 2
      if grep { -x $_ } qw(/usr/bin/mongosh /bin/mongosh);
   my $no_mongosh = "$tmpdir/bin-no-mongosh";
   mkdir $no_mongosh;
   for my $file ( glob("$fakebin/*") ) {
      (my $name = $file) =~ s{.*/}{};
      next if $name eq 'mongosh';
      symlink $file, "$no_mongosh/$name" or die "Cannot symlink $file: $OS_ERROR";
   }
   local $ENV{PATH} = "$no_mongosh:/usr/bin:/bin:/usr/sbin:/sbin";
   ($status, $output, $p) = collect_with("--system-only");
   is($status, 0, "--system-only --no-stalk without mongosh exits 0") or diag($output);
   ok(-f "$p-vmstat", "--system-only --no-stalk without mongosh collects system data");
}

# --system-only with a trigger that uses MongoDB still connects to it.
unlink $ENV{MONGOSH_ARGS_LOG};
my $stalk_out = run_capture_until(
   qr/Check results: /, 30,
   "bash", $tool, "--host", "localhost", "--port", "27017", "--system-only",
   "--no-collect", "--iterations", "1", "--sleep", "0", "--interval", "1",
   "--disk-pct-free", "1", "--verbose", "3", "--pid", "$tmpdir/system-only-stalk.pid",
);
ok(-e $ENV{MONGOSH_ARGS_LOG}, "--system-only --function status runs mongosh")
   or diag($stalk_out);

($status, $output) = collect_with("--system-only", "--mongodb-only");
like($output, qr/Both options --system-only and --mongodb-only specified/,
   "--system-only with --mongodb-only is reported");

# --collect-gdb, --collect-strace and --collect-tcpdump, for the PID and port
# the server reports (4242 and 27018 in the fake mongosh).
($status, $output, $p) = collect_with("--collect-gdb", "--collect-strace", "--collect-tcpdump");
is($status, 0, "--collect-gdb/strace/tcpdump exit 0") or diag($output);
like(slurp_file("$p-stacktrace"), qr/^gdb -ex set pagination 0 -ex thread apply all bt --batch -p 4242$/m,
   "--collect-gdb prints all stack traces of the server");
is(slurp_file("$p-strace"), "strace started\nstrace stopped\n", "--collect-strace is stopped at the end");
like(slurp_file("$p-tcpdump"), qr/^tcpdump -i any -s 4096 -w \S+ port 27018$/m,
   "--collect-tcpdump captures the server's port");
# The real ps: the fake one in PATH lists fixed processes.
my $running = `/bin/ps -ax -o command 2>/dev/null`;
unlike($running, qr/\Q$fakebin\E\/(?:strace|tcpdump)/, "strace and tcpdump are not left running");

# --notify-by-email
($status, $output) = collect_with("--notify-by-email", 'dba@example.com');
like(slurp_file($ENV{MAIL_LOG}), qr/^mail -s Collect triggered on \S+ dba\@example\.com\nNot stalking; collect triggered immediately on /m,
   "--notify-by-email sends an email");
like($output, qr/--notify-by-email=dba\@example\.com/, "--notify-by-email is in the options logged");

done_testing;
