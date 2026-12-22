#!/usr/bin/env perl

# --plugin hooks and a trg_plugin trigger, as in pt-stalk, and the plugins'
# connection to MongoDB.  Uses the fake commands; no MongoDB server.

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

my $hooks_log   = "$tmpdir/hooks.log";
my $trg_counter = "$tmpdir/trg-counter";

sub write_file {
   my ($file, $content) = @_;
   open my $fh, ">", $file or die "Cannot write $file: $OS_ERROR";
   print {$fh} $content;
   close $fh;
   return $file;
}

# Every hook appends its name to the log.  before_collect also records the
# prefix of the collection, which plugins can use, as in pt-stalk.
# after_collect_sleep records whether the collection still runs: as in
# pt-stalk, --sleep starts when the collection starts, not when it ends.
my $plugin = write_file("$tmpdir/plugin.sh", <<"SH");
before_stalk()         { echo "before_stalk" >> "$hooks_log"; }
before_collect()       { echo "before_collect \$prefix" >> "$hooks_log"; }
after_collect()        { collector=\$1; echo "after_collect \$1" >> "$hooks_log"; }
after_collect_sleep()  {
   kill -0 "\$collector" 2>/dev/null && state=running || state=done
   echo "after_collect_sleep \$state" >> "$hooks_log"
}
after_interval_sleep() { echo "after_interval_sleep" >> "$hooks_log"; }
after_stalk()          { echo "after_stalk" >> "$hooks_log"; }
SH

# The trigger value is 0 on the first two checks and 100 on the third.
my $trigger = write_file("$tmpdir/trigger.sh", <<"SH");
trg_plugin() {
   local n
   n=\$(cat "$trg_counter" 2>/dev/null || echo 0)
   n=\$((n + 1))
   echo "\$n" > "$trg_counter"
   if [ "\$n" -ge 3 ]; then echo 100; else echo 0; fi
}
SH

my $dest = "$tmpdir/collect";
my ($status, $output) = run_capture(
   "bash", $tool,
   "--host", "localhost", "--port", "27017",
   "--function", $trigger,
   "--plugin", $plugin,
   "--threshold", "50",
   "--cycles", "1",
   "--interval", "1",
   "--iterations", "1",
   "--run-time", "1",
   "--sleep", "0",
   "--disk-pct-free", "1",
   "--disk-bytes-free", "1",
   "--verbose", "3",
   "--dest", $dest,
   "--pid", "$tmpdir/pt-mongodb-stalk.pid",
);
is($status, 0, "stalking with a plugin exits 0") or diag($output);

my @hooks = split /\n/, slurp_file($hooks_log);
my ($prefix) = prefixes_in($dest);
my ($collector_pid) = map { m/^after_collect (\d+)$/ ? $1 : () } @hooks;
is_deeply(
   \@hooks,
   [
      "before_stalk",
      "after_interval_sleep",
      "after_interval_sleep",
      "before_collect " . ($prefix || ''),
      "after_collect " . ($collector_pid || ''),
      "after_collect_sleep running",
      "after_stalk",
   ],
   "hooks are called in order"
) or diag(join("\n", @hooks));
ok($collector_pid, "after_collect gets the collector's PID");
ok($prefix && -f "$dest/$prefix-trigger", "before_collect gets the collection's prefix");

like($output, qr/Check results: \Q$trigger\E\(connections\.active\)=0, matched=no, cycles_true=0/,
   "trg_plugin values below the threshold do not match");
like($output, qr/Check results: \Q$trigger\E\(connections\.active\)=100, matched=yes, cycles_true=1/,
   "trg_plugin value above the threshold matches");
like($output, qr/Collect 1 triggered/, "trg_plugin triggers the collection");
is(slurp_file($trg_counter), "3\n", "trg_plugin is called once per check");

# ###########################################################################
# Plugins run MongoDB commands connected as the tool is: a script with
# "$CMD_MONGOSH $EXT_ARGV script.js", or with mongo_eval.  The connection
# script is copied, as the tool removes it when it exits.
# ###########################################################################

my $plugin_js    = write_file("$tmpdir/plugin-script.js", "printjson(db.runCommand({ping: 1}));\n");
my $connect_copy = "$tmpdir/connect-copy.js";
my $mongo_plugin = write_file("$tmpdir/mongo-plugin.sh", <<"SH");
before_collect() {
   echo "\$EXT_ARGV" > "$tmpdir/ext-argv"
   cp "\${EXT_ARGV##* }" "$connect_copy"
   ls -l "\${EXT_ARGV##* }" > "$tmpdir/connect-mode"
   \$CMD_MONGOSH \$EXT_ARGV "$plugin_js"
   mongo_eval 'print("from mongo_eval")'
}
SH

unlink $ENV{MONGOSH_ARGS_LOG}, $ENV{MONGOSH_LOG};
($status, $output) = run_capture(
   "bash", $tool, @common_args,
   "--plugin", $mongo_plugin,
   "--iterations", "1", "--sleep", "0",
   "--dest", "$tmpdir/collect-mongo-plugin",
   "--pid", "$tmpdir/mongo-plugin.pid",
);
is($status, 0, "plugin running MongoDB commands exits 0") or diag($output);

my ($ext_argv) = split /\n/, slurp_file("$tmpdir/ext-argv");
like($ext_argv, qr{^--nodb --quiet \S+/mongo-connect\.js$},
   "\$EXT_ARGV is --nodb --quiet and the connection script");
like(slurp_file($connect_copy),
   qr{^db = connect\('mongodb://admin:S3cretPw\@localhost:27017/\?authSource=admin'\)\.getSiblingDB\("admin"\);$}m,
   "the connection script connects with the tool's URI and credentials");
like(slurp_file("$tmpdir/connect-mode"), qr/^-rw-------/,
   "the connection script is readable only by the user running the tool");

my @mongosh_args = split /\n/, slurp_file($ENV{MONGOSH_ARGS_LOG});
ok((grep { $_ eq "$ext_argv $plugin_js" } @mongosh_args),
   "\$CMD_MONGOSH \$EXT_ARGV runs the connection script, then the plugin's script")
   or diag(join("\n", @mongosh_args));
like(slurp_file($ENV{MONGOSH_LOG}), qr/^print\("from mongo_eval"\)$/m,
   "mongo_eval runs the plugin's script");
is_deeply([ grep { m/\Q$password\E/ } @mongosh_args ], [],
   "no password on the plugin's mongosh command lines");

# ###########################################################################
# --function: built-in names come before files in the current directory.
# ###########################################################################

# Each file records that it was sourced.  The tool stops right after reading
# --function, at the missing --plugin file, so no server is needed.
my $cwd_dir = "$tmpdir/cwd";
mkdir $cwd_dir;
my $sourced = "$tmpdir/sourced.log";
for my $name ( qw(status cpu mytrigger) ) {
   write_file("$cwd_dir/$name", "echo $name >> '$sourced'\ntrg_plugin() { echo 0; }\n");
}
sub sourced_for {
   my ($function) = @_;
   unlink $sourced;
   my $pid = fork();
   die "Cannot fork: $OS_ERROR" unless defined $pid;
   if ( !$pid ) {
      chdir $cwd_dir or die "Cannot chdir: $OS_ERROR";
      open STDOUT, ">", "/dev/null";
      open STDERR, ">", "/dev/null";
      exec "bash", $tool, "--function", $function, "--plugin", "$tmpdir/no-such-plugin", "--no-stalk";
      die "Cannot exec: $OS_ERROR";
   }
   waitpid($pid, 0);
   return -f $sourced ? slurp_file($sourced) : "";
}

is(sourced_for("status"), "", "--function status uses the built-in trigger, not ./status");
is(sourced_for("CPU"), "", "--function CPU uses the built-in trigger, not ./cpu");
is(sourced_for("./status"), "status\n", "--function ./status is the file");
is(sourced_for("mytrigger"), "mytrigger\n",
   "--function with a name that is not built-in is a file in the current directory");
($status, $output) = run_capture("bash", $tool, "--function", "$tmpdir/no-such-dir/status", "--no-stalk");
like($output, qr/Invalid --function value: \S+no-such-dir\/status/,
   "--function with a / that is not a file is invalid, not the built-in trigger");

done_testing;
