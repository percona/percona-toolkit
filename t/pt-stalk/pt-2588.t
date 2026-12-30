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

use PerconaTest;

# #############################################################################
# PT-2588: pt-stalk docs say plugins stop the tool by setting OKTORUN to 1,
# but the code stops on 0.
#
# OKTORUN starts at 1 and oktorun() stops the tool when it is 0.  A plugin
# stops pt-stalk by setting OKTORUN=0 (and, optionally, EXIT_REASON).
#
# These tests don't need a MySQL sandbox: they use --system-only (no MySQL
# connection check), --no-collect (no collectors) and a custom --function
# file as the trigger.
# #############################################################################

my $tmpdir   = "/tmp/pt-stalk.pt-2588.$PID";
my $pid_file = "$tmpdir/pt-stalk.pid";
my $trg_high = "$tmpdir/trg-high.sh";   # always above --threshold
my $trg_low  = "$tmpdir/trg-low.sh";    # never above --threshold
my $plugin   = "$tmpdir/plugin.sh";
my $hook_file = "$tmpdir/after_stalk_called";

sub write_file {
   my ($file, $content) = @_;
   open my $fh, '>', $file or die "Cannot write $file: $OS_ERROR";
   print {$fh} $content;
   close $fh;
}

sub run_stalk {
   my (%args) = @_;
   write_file($plugin, $args{plugin});
   unlink $pid_file;
   my $opts = $args{opts} || '';
   # timeout is a safety net: if OKTORUN=0 is ignored, pt-stalk without
   # --iterations would run forever.  Exit status 124 means it timed out.
   my $output = `timeout 60 $trunk/bin/pt-stalk --system-only --no-collect --function $args{function} --threshold 1 --cycles 1 --interval 1 --sleep 1 --run-time 1 --pid $pid_file --plugin $plugin $opts 2>&1`;
   my $retval = $CHILD_ERROR >> 8;
   return ($retval, $output);
}

diag(`rm -rf $tmpdir 2>/dev/null`);
diag(`mkdir -p $tmpdir`);

write_file($trg_high, "trg_plugin() {\n   echo 100\n}\n");
write_file($trg_low,  "trg_plugin() {\n   echo 0\n}\n");

my ($retval, $output);

# #############################################################################
# The documentation must say to set OKTORUN to 0.
# #############################################################################

my $tool = `cat $trunk/bin/pt-stalk`;
like(
   $tool,
   qr/Plugins can stop the tool by setting the global variable C<OKTORUN>\s+to C<0>/,
   "Docs: plugins stop the tool by setting OKTORUN to 0"
);

unlike(
   $tool,
   qr/setting the global variable C<OKTORUN>\s+to C<1>/,
   "Docs: no longer say to set OKTORUN to 1"
);

# #############################################################################
# OKTORUN=0 with EXIT_REASON in after_collect_sleep stops the tool after the
# first trigger, even without --iterations.
# #############################################################################

($retval, $output) = run_stalk(
   function => $trg_high,
   plugin   => <<'PLUGIN',
after_collect_sleep() {
   OKTORUN=0
   EXIT_REASON="plugin pt-2588 stopped the tool"
}
PLUGIN
);

is(
   $retval,
   0,
   "after_collect_sleep OKTORUN=0: exit 0 (did not time out)"
) or diag($output);

like(
   $output,
   qr/Exiting because plugin pt-2588 stopped the tool/,
   "after_collect_sleep OKTORUN=0: EXIT_REASON from plugin is logged"
) or diag($output);

like(
   $output,
   qr/Collect 1 triggered/,
   "after_collect_sleep OKTORUN=0: first trigger happened"
) or diag($output);

unlike(
   $output,
   qr/Collect 2 triggered/,
   "after_collect_sleep OKTORUN=0: no second trigger"
) or diag($output);

ok(
   !-f $pid_file,
   "after_collect_sleep OKTORUN=0: PID file removed"
);

# #############################################################################
# OKTORUN=0 without EXIT_REASON in after_interval_sleep: the trigger never
# fires, the tool stops after the first check, and the default exit reason
# is used.
# #############################################################################

($retval, $output) = run_stalk(
   function => $trg_low,
   # Non-matching checks are logged only at --verbose 3.
   opts     => '--verbose 3',
   plugin   => <<'PLUGIN',
after_interval_sleep() {
   OKTORUN=0
}
PLUGIN
);

is(
   $retval,
   0,
   "after_interval_sleep OKTORUN=0: exit 0 (did not time out)"
) or diag($output);

like(
   $output,
   qr/Exiting because OKTORUN is false/,
   "after_interval_sleep OKTORUN=0: default EXIT_REASON is logged"
) or diag($output);

my $checks = () = $output =~ /Check results:/g;
is(
   $checks,
   1,
   "after_interval_sleep OKTORUN=0: only one trigger check"
) or diag($output);

unlike(
   $output,
   qr/Collect \d+ triggered/,
   "after_interval_sleep OKTORUN=0: trigger never fired"
) or diag($output);

# #############################################################################
# OKTORUN=0 in before_stalk: the tool never stalks, but after_stalk is
# still called.
# #############################################################################

unlink $hook_file;
($retval, $output) = run_stalk(
   function => $trg_high,
   plugin   => <<"PLUGIN",
before_stalk() {
   OKTORUN=0
   EXIT_REASON="stopped in before_stalk"
}
after_stalk() {
   touch $hook_file
}
PLUGIN
);

is(
   $retval,
   0,
   "before_stalk OKTORUN=0: exit 0 (did not time out)"
) or diag($output);

like(
   $output,
   qr/Exiting because stopped in before_stalk/,
   "before_stalk OKTORUN=0: EXIT_REASON from plugin is logged"
) or diag($output);

unlike(
   $output,
   qr/Check results:/,
   "before_stalk OKTORUN=0: no trigger checks"
) or diag($output);

ok(
   -f $hook_file,
   "before_stalk OKTORUN=0: after_stalk hook still called"
);

# #############################################################################
# OKTORUN=1 (what the old docs said) does not stop the tool: it runs all
# --iterations.
# #############################################################################

($retval, $output) = run_stalk(
   function => $trg_high,
   opts     => '--iterations 3',
   plugin   => <<'PLUGIN',
after_collect_sleep() {
   OKTORUN=1
}
PLUGIN
);

is(
   $retval,
   0,
   "OKTORUN=1: exit 0"
) or diag($output);

my $collects = () = $output =~ /Collect \d+ triggered/g;
is(
   $collects,
   3,
   "OKTORUN=1: does not stop the tool, all 3 iterations run"
) or diag($output);

like(
   $output,
   qr/Exiting because no more iterations/,
   "OKTORUN=1: tool exits because of --iterations"
) or diag($output);

# #############################################################################
# Done.
# #############################################################################
diag(`rm -rf $tmpdir 2>/dev/null`);
done_testing;
