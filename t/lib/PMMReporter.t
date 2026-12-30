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

use IO::Socket::INET;
use File::Temp qw(tempfile tempdir);
use POSIX ();
use Time::HiRes qw(sleep time);

use HTTP::Micro;
use PMMReporter;
use PMMFakeClient;

# ###########################################################################
# A fake PMM client (pmm-agent and vmagent on one port).
# ###########################################################################
my $fake      = PMMFakeClient->new();
my $port      = $fake->port();
my $agent_url = $fake->agent_url();
my $status_json = $fake->status_json();
my $dir       = tempdir(CLEANUP => 1);

sub pushed       { return $fake->pushed(); }
sub reset_pushed { $fake->reset(); }
sub wait_for     { return $fake->wait_for(@_); }

# Run code, return what it printed and warned.
sub capture {
   my ($code) = @_;
   my ($out, $err) = ('', '');
   open my $fh, '>', \$out or die $OS_ERROR;
   my $old = select $fh;
   local $SIG{__WARN__} = sub { $err .= $_[0] };
   my @r = eval { $code->() };
   my $e = $EVAL_ERROR;
   select $old;
   close $fh;
   die $e if $e;
   return ($out, $err, @r);
}

# ###########################################################################
# Redaction
# ###########################################################################
is(
   PMMReporter::redact_command('pt-online-schema-change',
      '--alter', 'ADD COLUMN c INT', '--execute',
      'h=db1,P=3306,u=root,p=s3cret,D=test,t=t1'),
   "pt-online-schema-change --alter 'ADD COLUMN c INT' --execute "
      . "h=db1,P=3306,u=root,p=***,D=test,t=t1",
   'DSN password redacted, args quoted'
);

is_deeply(
   [ PMMReporter::redact_args(
      '--password', 'x1', '--password=x2', '-p', 'x3', '-px4',
      '--replica-password', 'x5', '--slave-password=x6',
      '--check-replica-lag=h=r1,p=x7', 'p=x8', 'h=a,p=x\,9,D=d',
      '--ask-pass', 'D=d,t=t', '-P', '3307') ],
   [ '--password', '***', '--password=***', '-p', '***', '-p***',
     '--replica-password', '***', '--slave-password=***',
     '--check-replica-lag=h=r1,p=***', 'p=***', 'h=a,p=***,D=d',
     '--ask-pass', 'D=d,t=t', '-P', '3307' ],
   'All password forms redacted; --ask-pass and -P left alone'
);

is_deeply(
   [ PMMReporter::redact_args('--alter', 'ENGINE=InnoDB',
      '--max-load', 'Threads_running=50') ],
   [ '--alter', 'ENGINE=InnoDB', '--max-load', 'Threads_running=50' ],
   'Values that only look like key=value are not touched'
);

# ###########################################################################
# Target address
# ###########################################################################
is(
   PMMReporter::dsn_target({ h => 'db1', P => 3307 }),
   'db1:3307',
   'Target from h and P'
);
is(
   PMMReporter::dsn_target({ h => 'db1' }),
   'db1:3306',
   'Default port 3306'
);
is(
   PMMReporter::dsn_target({ h => 'localhost', S => '/tmp/m.sock' }),
   'localhost:/tmp/m.sock',
   'localhost with socket'
);
is(PMMReporter::dsn_target({ D => 'x' }), 'localhost', 'No host');

my ($cnf_fh, $cnf) = tempfile(DIR => $dir);
print $cnf_fh "[mysql]\nhost=wrong\n[client]\nuser=root\nhost = \"127.0.0.1\"\nport=3307\n";
close $cnf_fh;
is(
   PMMReporter::dsn_target({ F => $cnf, D => 'x' }),
   '127.0.0.1:3307',
   'Host and port from the [client] group of F='
);
is(
   PMMReporter::dsn_target({ F => $cnf, h => 'db2' }),
   'db2:3307',
   'DSN host wins over F=, port from F='
);

# ###########################################################################
# pmm-agent status
# ###########################################################################
my $st = PMMReporter::parse_agent_status($status_json);
is_deeply(
   $st,
   { node_name => 'test-node', vmagent_port => $port,
     vmagent_status => 'AGENT_STATUS_RUNNING' },
   'Parse pmm-agent status'
);

(my $truncated = $status_json) =~ s/"server_info".*//s;
is_deeply(
   PMMReporter::parse_agent_status($truncated),
   $st,
   'Parse a status that is not valid JSON'
);

is(
   PMMReporter::parse_agent_status('<html>nope</html>'),
   undef,
   'Not a pmm-agent status'
);

is(
   PMMReporter::_dechunk("4\r\nWiki\r\n6;ext=1\r\npedia \r\nE\r\nin \r\n\r\nchunks.\r\n0\r\n\r\n"),
   "Wikipedia in \r\n\r\nchunks.",
   'Decode a chunked body'
);

my $status_res = PMMReporter->new(tool => 't')->_http('GET', "$agent_url/local/Status");
is($status_res->{status}, 200, 'GET a chunked response: status');
is($status_res->{content}, $status_json, 'GET a chunked response: body');

# ###########################################################################
# Prometheus text format
# ###########################################################################
is(
   PMMReporter::format_sample('m', [[a => 'x"y'], [b => "1\n2"]],
      [[c => 'back\\slash']], 1.5),
   "m{a=\"x\\\"y\",b=\"1\\n2\",c=\"back\\\\slash\"} 1.500\n",
   'Label values escaped'
);
is(PMMReporter::format_sample('m', [], [], 42), "m 42\n", 'No labels');

# ###########################################################################
# A full run, with the reporter child process
# ###########################################################################
reset_pushed();
my $r = PMMReporter->new(
   tool      => 'pt-online-schema-change',
   version   => '3.7.2',
   agent_url => $agent_url,
   target    => 'db1:3306',
   db        => 'test',
   table     => 't1',
   command   => "pt-online-schema-change --execute h=db1,p=***",
   heartbeat => 1,
   user      => 'tester',
);
my ($out, $err, $ok) = capture(sub { $r->start() });
ok($ok, 'start() finds the fake PMM client');
like(
   $out,
   qr/^PMM: reporting run \S+ to PMM through the PMM client on this host \(node test-node\)\.$/m,
   'start() says the run is reported'
);
is($err, '', 'No warnings at start');
ok($r->{child_pid}, 'Reporter child started');

ok(
   wait_for(qr/pt_run_active\{[^}]*stage="prepare"\} 1/),
   'Child pushes the first heartbeat'
);
like(
   pushed(),
   qr/run_id="[^"]+",node_name="test-node",target="db1:3306",db="test",table="t1",user="tester"/,
   'Run labels'
);

$r->stage('copy_rows');
$r->rows_estimate(1000);
$r->rows_copied(250);
ok(
   wait_for(qr/pt_run_active\{[^}]*stage="copy_rows"\} 1/),
   'Stage change pushed'
);
like(
   pushed(),
   qr/pt_run_active\{[^}]*stage="prepare"\} 0/,
   'Previous stage marked inactive'
);
ok(
   wait_for(qr/pt_run_live_progress_ratio\{[^}]*\} 0\.250/),
   'Progress pushed'
);

reset_pushed();
ok(
   wait_for(qr/pt_run_active\{[^}]*stage="copy_rows"\} 1/, 3),
   'Heartbeat repeats while idle'
);

$r->rows_copied(1000);
$r->stage('swap_tables');
($out, $err) = capture(sub { $r->finish(exit_status => 0) });
like(
   $out,
   qr/^PMM: run \S+ recorded in PMM: ok, \d+s\.$/m,
   'finish() says the run was recorded'
);
is($err, '', 'No warnings at finish');
ok(!$r->{child_pid}, 'Child reaped');

my $p = pushed();
like(
   $p,
   qr/pt_run_duration_seconds\{[^}]*outcome="ok"\} \d/,
   'Duration recorded'
);
like(
   $p,
   qr/pt_run_exit_status\{[^}]*outcome="ok"\} 0\n/,
   'Exit status recorded'
);
like(
   $p,
   qr/pt_run_rows_copied\{[^}]*outcome="ok"\} 1000\n/,
   'Final row count recorded, not the throttled one'
);
like(
   $p,
   qr/pt_run_stage_seconds\{[^}]*outcome="ok",stage="copy_rows"\} /,
   'Per-stage time recorded'
);
like(
   $p,
   qr/pt_run_info\{[^}]*outcome="ok",version="3.7.2",last_stage="swap_tables",dry_run="no",command="pt-online-schema-change --execute h=db1,p=\*\*\*"\} 1/,
   'Run info with redacted command'
);
like(
   $p,
   qr/pt_run_active\{[^}]*stage="swap_tables"\} 0/,
   'Run no longer active'
);
unlike($p, qr/s3cret/, 'No password anywhere');

($out, $err) = capture(sub { $r->finish(exit_status => 1) });
is($out . $err, '', 'Second finish() does nothing');

# ###########################################################################
# Outcomes, without a child process
# ###########################################################################
my %outcome_case = (
   'failed'      => sub { $_[0]->finish(exit_status => 11) },
   'dry-run'     => sub { $_[0]->finish(exit_status => 0) },
   'interrupted' => sub { $_[0]->note_signal('INT'); $_[0]->finish(exit_status => 1) },
);
foreach my $want ( sort keys %outcome_case ) {
   reset_pushed();
   my $rr = PMMReporter->new(
      tool => 'pt-online-schema-change', agent_url => $agent_url,
      fork => 0, dry_run => ($want eq 'dry-run' ? 1 : 0),
   );
   capture(sub { $rr->start() });
   ok(!$rr->{child_pid}, "$want: no child with fork => 0");
   like(
      pushed(),
      qr/pt_run_active\{[^}]*stage="prepare"\} 1/,
      "$want: start pushed directly"
   );
   capture(sub { $outcome_case{$want}->($rr) });
   like(
      pushed(),
      qr/pt_run_duration_seconds\{[^}]*outcome="\Q$want\E"\}/,
      "$want: outcome recorded"
   );
}

# ###########################################################################
# No PMM client: says so, sends nothing, never dies
# ###########################################################################
my $closed = IO::Socket::INET->new(LocalAddr => '127.0.0.1', LocalPort => 0,
   Listen => 1);
my $dead_port = $closed->sockport();
close $closed;
my $none = PMMReporter->new(
   tool => 'pt-online-schema-change',
   agent_url => "http://127.0.0.1:$dead_port", timeout => 1,
);
($out, $err, $ok) = capture(sub { $none->start() });
ok(!$ok, 'No PMM client: start() returns false');
like(
   $err,
   qr/^PMM: no PMM client found on this host \(cannot reach pmm-agent at \S+: .+\)\. This run will not be reported to PMM\.$/m,
   'No PMM client: says so'
);
($out, $err) = capture(sub { $none->stage('x'); $none->finish(exit_status => 0) });
is($out . $err, '', 'No PMM client: later calls are silent no-ops');

# Unreachable vmagent with an explicit push URL.
my $bad = PMMReporter->new(
   tool => 'pt-online-schema-change', agent_url => $agent_url,
   push_url => "http://127.0.0.1:$dead_port/api/v1/import/prometheus",
   timeout => 1,
);
($out, $err, $ok) = capture(sub { $bad->start() });
ok(!$ok, 'Unreachable vmagent: start() returns false');
like(
   $err,
   qr/cannot reach the PMM client's vmagent at http:\/\/127\.0\.0\.1:$dead_port/,
   'Unreachable vmagent: says so'
);

# ###########################################################################
# Event counts (pt-replica-restart restarts) and the end reason
# ###########################################################################
reset_pushed();
my $ev = PMMReporter->new(
   tool      => 'pt-replica-restart',
   agent_url => $agent_url,
   target    => 'replica1:3306',
   heartbeat => 3,
);
capture(sub { $ev->start() });
$ev->stage('watching');
ok(
   wait_for(qr/pt_run_active\{[^}]*stage="watching"\} 1/),
   'Watcher: stage pushed'
);
my $count_pushes = sub { my $n = () = pushed() =~ m/^pt_run_live_events\{[^}]*errno="1062"/mg; $n };
foreach my $i ( 1..200 ) {
   $ev->event_count('restart', [[errno => 1062], [action => 'skip']]);
   sleep 0.005;
}
$ev->event_count('restart', [[errno => 1032], [action => 'skip']]);
ok(
   wait_for(qr/pt_run_live_events\{[^}]*event="restart",errno="1062",action="skip"\} 200\n/, 5),
   'Watcher: the last count of a burst is sent without more events'
);
like(
   pushed(),
   qr/pt_run_live_events\{[^}]*errno="1032",action="skip"\} 1\n/,
   'Watcher: second errno sent too'
);
cmp_ok(
   $count_pushes->(),
   '<=',
   2,
   'Watcher: 201 restarts in about a second cause at most 2 pushes'
);
like(
   pushed(),
   qr/pt_run_live_last_event_time_seconds\{[^}]*event="restart"\} \d+\.\d+/,
   'Watcher: time of last restart'
);
$ev->note_reason("run-time\n reached");
($out, $err) = capture(sub { $ev->finish(exit_status => 0) });
like($out, qr/recorded in PMM: ok/, 'Watcher: run recorded');
$p = pushed();
like(
   $p,
   qr/pt_run_events\{[^}]*outcome="ok",event="restart",errno="1062",action="skip"\} 200\n/,
   'Watcher: final count per errno is exact'
);
like(
   $p,
   qr/pt_run_events\{[^}]*outcome="ok",event="restart",errno="1032",action="skip"\} 1\n/,
   'Watcher: second errno counted on its own'
);
like(
   $p,
   qr/pt_run_last_event_time_seconds\{[^}]*outcome="ok",event="restart"\} \d/,
   'Watcher: last restart time in the run record'
);
like(
   $p,
   qr/pt_run_info\{[^}]*last_stage="watching",dry_run="no",reason="run-time reached"\} 1/,
   'Watcher: reason in run info, whitespace folded'
);

reset_pushed();
my $sig = PMMReporter->new(tool => 'pt-replica-restart', agent_url => $agent_url, fork => 0);
capture(sub { $sig->start() });
$sig->note_signal('TERM');
capture(sub { $sig->finish(exit_status => 1) });
like(
   pushed(),
   qr/pt_run_info\{[^}]*outcome="interrupted",[^}]*reason="signal TERM"\} 1/,
   'Signal: reason names the signal'
);

# ###########################################################################
# Stages that come back (pt-table-checksum pauses), counts of more than one,
# and the cap on label sets per event
# ###########################################################################
reset_pushed();
my $ck = PMMReporter->new(tool => 'pt-table-checksum', agent_url => $agent_url,
   fork => 0, heartbeat => 3600);
capture(sub { $ck->start() });
$ck->stage('checksum');
$ck->stage('wait_replica_lag');
$ck->stage('checksum');
my $pushes = () = pushed() =~ m/^pt_run_live_start_time_seconds/mg;
$ck->stage('checksum');
is(
   scalar(() = pushed() =~ m/^pt_run_live_start_time_seconds/mg),
   $pushes,
   'Stages: same stage again sends nothing'
);
# Switch back and forth before the next push, as the child does between
# throttled pushes.
is(
   $ck->_apply_line(PMMReporter::_line('stage', 'wait_replica_lag')),
   2,
   'Stages: a stage seen before is sent soon, not now'
);
$ck->_apply_line(PMMReporter::_line('stage', 'checksum'));
my $live = $ck->live_payload();
is(
   scalar(() = $live =~ m/^pt_run_active\{[^}]*stage="checksum"\}/mg),
   1,
   'Stages: a stage that comes back is sent once'
);
like(
   $live,
   qr/^pt_run_active\{[^}]*stage="checksum"\} 1$/m,
   'Stages: current stage is 1'
);
like(
   $live,
   qr/^pt_run_active\{[^}]*stage="wait_replica_lag"\} 0$/m,
   'Stages: left stage is 0'
);
is(
   $ck->_apply_line(PMMReporter::_line('stage', 'wait_max_load')),
   1,
   'Stages: a new stage is sent now'
);

$ck->event_count('diff_chunks', [[db => 'd'], [table => 't']], 7);
$ck->event_count('diff_chunks', [[db => 'd'], [table => 't']], 3);
$ck->event_count('diff_chunks', [[db => 'd'], [table => 't']], $_) for (0, -1, 'x');
foreach my $i ( 1..105 ) {
   $ck->event_count('table_skipped', [[db => 'd'], [table => "t$i"]]);
}
$ck->event_count('table_skipped', [[db => 'd'], [table => 't1']]);
$ck->event_count('table_skipped', [[db => 'd'], [table => 't103']]);
capture(sub { $ck->finish(exit_status => 0) });
$p = pushed();
like(
   $p,
   qr/^pt_run_events\{[^}]*event="diff_chunks",db="d",table="t"\} 10$/m,
   'Counts: a count can be more than one; bad counts are ignored'
);
is(
   scalar(() = $p =~ m/^pt_run_events\{[^}]*event="table_skipped",db="d"/mg),
   100,
   'Counts: at most 100 label sets per event'
);
like(
   $p,
   qr/^pt_run_events\{[^}]*event="table_skipped",db="d",table="t1"\} 2$/m,
   'Counts: a known label set is still counted on its own'
);
like(
   $p,
   qr/^pt_run_events\{[^}]*event="table_skipped",overflow="yes"\} 6$/m,
   'Counts: the rest are counted under overflow="yes"'
);
my %stage_lines;
$stage_lines{$1}++ while $p =~ m/^pt_run_stage_seconds\{[^}]*stage="([^"]+)"\}/mg;
is_deeply(
   \%stage_lines,
   { prepare => 1, checksum => 1, wait_replica_lag => 1, wait_max_load => 1 },
   'Stages: time per stage is sent once per stage'
);

# ###########################################################################
# The tool is killed with SIGKILL: the child records outcome killed.
# ###########################################################################
reset_pushed();
my $tool_pid = fork();
die "Cannot fork: $OS_ERROR" unless defined $tool_pid;
if ( $tool_pid == 0 ) {
   open STDOUT, '>', '/dev/null';
   my $k = PMMReporter->new(
      tool => 'pt-online-schema-change', agent_url => $agent_url,
      heartbeat => 60,
   );
   $k->start();
   $k->stage('copy_rows');
   sleep 0.3;
   kill 'KILL', $PID;
   sleep 5;
   POSIX::_exit(0);
}
waitpid($tool_pid, 0);
ok(
   wait_for(qr/pt_run_duration_seconds\{[^}]*outcome="killed"\}/, 5),
   'SIGKILL: run recorded as killed'
);
like(
   pushed(),
   qr/pt_run_info\{[^}]*outcome="killed",[^}]*last_stage="copy_rows"/,
   'SIGKILL: last stage recorded'
);

# A label of an event with the name of a run label replaces it: no sample
# has the same label twice.
is(
   PMMReporter::format_sample('pt_run_events',
      [ [ tool => 't' ], [ db => 'run_db' ], [ table => undef ] ],
      [ [ event => 'e' ], [ db => 'event_db' ], [ table => 't1' ] ], 2),
   qq{pt_run_events{tool="t",db="event_db",event="e",table="t1"} 2\n},
   'format_sample: an event label replaces a run label of the same name'
);

# A process the tool forks inherits the reporter but cannot end the run.
{
   reset_pushed();
   my $r = PMMReporter->new(tool => 'pt-test', agent_url => $agent_url,
      heartbeat => 60);
   $r->start();
   my $pid = fork();
   die "Cannot fork: $OS_ERROR" unless defined $pid;
   if ( $pid == 0 ) {
      $r->stage('forked');
      $r->finish(exit_status => 3);
      POSIX::_exit(0);
   }
   waitpid($pid, 0);
   ok(!$r->{finished}, 'Forked process: does not finish the run');
   $r->finish(exit_status => 0);
   ok(
      wait_for(qr/pt_run_info\{[^}]*outcome="ok"/),
      'Forked process: the tool ends the run'
   );
   unlike(
      pushed(),
      qr/stage="forked"|outcome="failed"/,
      'Forked process: sends nothing'
   );
}

# The reporter's child is gone: writing to it must not kill the tool with
# SIGPIPE, and the tool's SIGPIPE action is left as it is.
{
   my $pid = fork();
   die "Cannot fork: $OS_ERROR" unless defined $pid;
   if ( $pid == 0 ) {
      $SIG{PIPE} = 'DEFAULT';
      my $r = PMMReporter->new(tool => 'pt-test', agent_url => $agent_url,
         heartbeat => 60);
      open STDOUT, '>', '/dev/null';
      $r->start();
      kill 'KILL', $r->{child_pid};
      waitpid($r->{child_pid}, 0);
      $r->stage('one');
      $r->stage('two');
      POSIX::_exit($SIG{PIPE} eq 'DEFAULT' ? 0 : 2);
   }
   waitpid($pid, 0);
   is($CHILD_ERROR, 0, 'Child gone: no SIGPIPE, SIGPIPE action unchanged');
}

# A TERM to the process group reaches the reporter's child too: it must not
# die before the tool says how the run ended.
{
   reset_pushed();
   my $r = PMMReporter->new(
      tool      => 'pt-test',
      agent_url => $agent_url,
      heartbeat => 60,
   );
   capture(sub { $r->start() });
   ok(wait_for(qr/pt_run_active/), 'TERM to the child: child is running');
   kill 'TERM', $r->{child_pid};
   sleep 0.3;
   is(
      waitpid($r->{child_pid}, POSIX::WNOHANG()),
      0,
      'TERM to the child: ignored'
   );
   ($out, $err) = capture(sub { $r->finish(exit_status => 0) });
   like($out, qr/recorded in PMM: ok/, 'TERM to the child: run recorded');
}

# The child is killed after the tool has told it how the run ended, but
# before it read that: the tool sends the run record itself.
{
   reset_pushed();
   my $r = PMMReporter->new(
      tool      => 'pt-test',
      agent_url => $agent_url,
      heartbeat => 60,
   );
   capture(sub { $r->start() });
   ok(wait_for(qr/pt_run_active/), 'Child killed at the end: child is running');
   my $child = $r->{child_pid};
   kill 'STOP', $child;
   my $killer = fork();
   die "Cannot fork: $OS_ERROR" unless defined $killer;
   if ( $killer == 0 ) {
      sleep 1;
      kill 'KILL', $child;
      POSIX::_exit(0);
   }
   ($out, $err) = capture(sub { $r->finish(exit_status => 0) });
   waitpid($killer, 0);
   like(
      pushed(),
      qr/pt_run_info\{[^}]*outcome="ok"/,
      'Child killed at the end: the tool sends the run record'
   );
   like($out, qr/recorded in PMM: ok/, 'Child killed at the end: says so');
}

# ###########################################################################
# info: more labels for pt_run_info (pt-upgrade's second host)
# ###########################################################################
{
   my $r = PMMReporter->new(tool => 'pt-upgrade', fork => 0,
      node_name => 'n1', target => 'db1:3306',
      info => [ [ mode => 'compare' ], [ host2 => 'db2:3306' ],
                [ tool => 'nope' ], [ 'Bad-Name' => 'x' ], [ empty => '' ] ]);
   my $info = join("\n", grep { m/^pt_run_info/ } split(/\n/, $r->final_payload()));
   like(
      $info,
      qr/,mode="compare",host2="db2:3306"/,
      'info: labels added to pt_run_info'
   );
   is(() = $info =~ m/tool=/g, 1, 'info: a taken label name is ignored');
   unlike(
      $info,
      qr/Bad-Name|empty=/,
      'info: invalid names and empty values left out'
   );
}

# ###########################################################################
# exit_on_signals(): SIGTERM kills the tool at once, even in the middle of
# a call that Perl's usual handlers would wait for, with the same exit as
# without a handler; the child records the run as interrupted.
# ###########################################################################
{
   my $n = PMMReporter->new(tool => 'pt-table-sync', fork => 0,
      agent_url => $agent_url);
   capture(sub { $n->start() });
   ok(!$n->exit_on_signals(), 'exit_on_signals: not without a child');
   capture(sub { $n->finish() });
}

reset_pushed();
pipe(my $ready_r, my $ready_w) or die "Cannot pipe: $OS_ERROR";
pipe(my $block_r, my $block_w) or die "Cannot pipe: $OS_ERROR";
$tool_pid = fork();
die "Cannot fork: $OS_ERROR" unless defined $tool_pid;
if ( $tool_pid == 0 ) {
   close $ready_r;
   open STDOUT, '>', '/dev/null';
   my $k = PMMReporter->new(
      tool => 'pt-table-sync', agent_url => $agent_url, heartbeat => 60,
   );
   $k->start();
   my $installed = $k->exit_on_signals(qw(HUP INT TERM)) ? 1 : 0;
   $k->stage('sync');
   syswrite($ready_w, "$installed\n");
   # A read that blocks until the test closes the pipe, like a query that
   # waits: a deferred %SIG handler would run only after it returns.
   close $block_w;
   sysread($block_r, my $buf, 1);
   POSIX::_exit(0);
}
close $ready_w;
close $block_r;
my $installed = <$ready_r>;
chomp($installed) if defined $installed;
is($installed, 1, 'exit_on_signals: installed with a child');
sleep 0.5;
my $t0 = time;
kill 'TERM', $tool_pid;
waitpid($tool_pid, 0);
my $status = $?;
ok(time - $t0 < 3, 'exit_on_signals: SIGTERM stops the tool at once');
ok(
   POSIX::WIFSIGNALED($status) && POSIX::WTERMSIG($status) == POSIX::SIGTERM(),
   'exit_on_signals: the tool is killed by SIGTERM, as without a handler'
);
ok(
   wait_for(qr/pt_run_duration_seconds\{[^}]*outcome="interrupted"\}/, 5),
   'exit_on_signals: run recorded as interrupted'
);
my $ip = pushed();
like(
   $ip,
   qr/pt_run_exit_status\{[^}]*outcome="interrupted"\} 143$/m,
   'exit_on_signals: exit status 128 + 15'
);
like(
   $ip,
   qr/pt_run_info\{[^}]*outcome="interrupted",[^}]*last_stage="sync",[^}]*reason="signal TERM"/,
   'exit_on_signals: reason and last stage'
);

# After finish() the handlers are gone: the signal does its default again.
{
   my $k = PMMReporter->new(tool => 'pt-table-sync', agent_url => $agent_url,
      heartbeat => 60);
   capture(sub { $k->start() });
   $k->exit_on_signals('USR1');
   my $during = POSIX::SigAction->new();
   POSIX::sigaction(POSIX::SIGUSR1(), undef, $during);
   capture(sub { $k->finish() });
   my $after = POSIX::SigAction->new();
   POSIX::sigaction(POSIX::SIGUSR1(), undef, $after);
   ok(ref $during->handler eq 'CODE', 'exit_on_signals: handler installed');
   is(
      $after->handler,
      'DEFAULT',
      'exit_on_signals: finish() restores the old handler'
   );
}

# ###########################################################################
# Done.
# ###########################################################################
$fake->stop();
done_testing;
