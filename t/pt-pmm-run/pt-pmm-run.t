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
use File::Temp qw(tempdir);
use POSIX ();
use Time::HiRes qw(sleep);

use PMMFakeClient;

# pt-pmm-run needs no MySQL: the commands it runs here are sh and perl.
my $trunk = $ENV{PERCONA_TOOLKIT_BRANCH};
my $tool  = "$trunk/bin/pt-pmm-run";
require $tool;

my $pmm  = PMMFakeClient->new();
my $dir  = tempdir(CLEANUP => 1);
my @pmm  = ('--pmm-agent-url', $pmm->agent_url());
my ($out, $err, $status);

# Run pt-pmm-run in a new process: it forks, execs and may kill itself
# with the command's signal.  Sets $out, $err and $status (wait status).
sub run {
   my ( @args ) = @_;
   $pmm->reset();
   my $pid = fork();
   die "Cannot fork: $OS_ERROR" unless defined $pid;
   if ( $pid == 0 ) {
      open STDOUT, '>', "$dir/out" or die $OS_ERROR;
      open STDERR, '>', "$dir/err" or die $OS_ERROR;
      open STDIN,  '<', '/dev/null' or die $OS_ERROR;
      { no warnings; exec $EXECUTABLE_NAME, $tool, @args; }
      POSIX::_exit(99);
   }
   waitpid($pid, 0);
   $status = $CHILD_ERROR;
   $out = slurp("$dir/out");
   $err = slurp("$dir/err");
   return;
}

sub slurp {
   my ( $file ) = @_;
   open my $fh, '<', $file or return '';
   local $INPUT_RECORD_SEPARATOR = undef;
   my $s = <$fh>;
   close $fh;
   return defined $s ? $s : '';
}

sub info {
   return $pmm->pushed() =~ m/^(pt_run_info\{[^\n]*)/m ? $1 : '';
}

# #############################################################################
# A command that works: its output is unchanged, the run is recorded.
# #############################################################################
run(@pmm, 'sh', '-c', 'echo hello; exit 0');
is($status, 0, 'ok: exit status 0');
is($out, "hello\n", 'ok: stdout is only the command output');
like($err, qr/^PMM: reporting run \S+ to PMM/m, 'ok: PMM messages on stderr');
ok($pmm->wait_for(qr/pt_run_info\{[^}]*outcome="ok"/), 'ok: recorded as ok');
my $info = info();
like($info, qr/tool="sh"/, 'ok: tool is the command name');
like(
   $info,
   qr/command="sh -c 'echo hello; exit 0'"/,
   'ok: command line sent'
);
like($info, qr/wrapper="pt-pmm-run \d/, 'ok: wrapper label');
like($info, qr/pid="\d+"/, 'ok: pid label');
like($info, qr/interactive="no"/, 'ok: not interactive');
like(
   $pmm->pushed(),
   qr/^pt_run_duration_seconds\{[^}]*outcome="ok"\} [\d.]+$/m,
   'ok: duration sent'
);
like(
   $pmm->pushed(),
   qr/^pt_run_exit_status\{[^}]*\} 0$/m,
   'ok: exit status sent'
);
like(
   $pmm->pushed(),
   qr/^pt_run_cpu_seconds\{[^}]*mode="user"\} [\d.]+$/m,
   'ok: CPU time sent'
);

# #############################################################################
# Exit statuses and outcomes.
# #############################################################################
run(@pmm, '--quiet', 'sh', '-c', 'echo to-stderr >&2; exit 3');
is($status >> 8, 3, 'exit 3: same exit status');
is(
   $err,
   "to-stderr\n",
   '--quiet: no PMM messages, stderr of the command unchanged'
);
ok(
   $pmm->wait_for(qr/outcome="failed"[^}]*reason="exit status 3"/),
   'exit 3: failed, reason exit status 3'
);

run(@pmm, '--quiet', '--ok-exit-codes', '0,3', 'sh', '-c', 'exit 3');
is($status >> 8, 3, '--ok-exit-codes: same exit status');
ok($pmm->wait_for(qr/pt_run_info\{[^}]*outcome="ok"/), '--ok-exit-codes: ok');

run(@pmm, '--quiet', 'sh', '-c', 'exit 0', 'sh', '--dry-run');
ok(
   $pmm->wait_for(qr/pt_run_info\{[^}]*outcome="dry-run"/),
   '--dry-run: dry-run'
);

run(@pmm, '--quiet', 'no-such-command-pt-pmm-run');
is($status >> 8, 127, 'not found: exit status 127');
like($err, qr/cannot run no-such-command-pt-pmm-run/, 'not found: says so');
ok(
   $pmm->wait_for(qr/outcome="failed"[^}]*reason="cannot run no-such-command/),
   'not found: failed, reason cannot run'
);

# #############################################################################
# Signals.
# #############################################################################
run(@pmm, '--quiet', 'sh', '-c', 'kill -TERM $$');
is($status & 127, POSIX::SIGTERM(), 'TERM: pt-pmm-run killed by TERM too');
ok(
   $pmm->wait_for(qr/outcome="interrupted"[^}]*reason="signal TERM"/),
   'TERM: interrupted, reason signal TERM'
);

run(@pmm, '--quiet', 'sh', '-c', 'kill -KILL $$');
is($status & 127, POSIX::SIGKILL(), 'KILL: pt-pmm-run killed by KILL too');
ok(
   $pmm->wait_for(qr/outcome="killed"[^}]*reason="signal KILL"/),
   'KILL: killed'
);

run(@pmm, '--quiet', $EXECUTABLE_NAME, '-e', 'kill "SEGV", $$');
is($status >> 8, 128 + POSIX::SIGSEGV(), 'SEGV: exit status 128 + 11');
ok(
   $pmm->wait_for(qr/outcome="failed"[^}]*reason="signal SEGV/),
   'SEGV: failed'
);

# TERM sent to pt-pmm-run is passed on to the command.
{
   $pmm->reset();
   my $pid = fork();
   if ( $pid == 0 ) {
      open STDOUT, '>', "$dir/out";
      open STDERR, '>', "$dir/err";
      { no warnings; exec $EXECUTABLE_NAME, $tool, @pmm, '--quiet', $EXECUTABLE_NAME, '-e',
         '$SIG{TERM} = sub { print "got TERM\n"; exit 5 }; sleep 20'; }
      POSIX::_exit(99);
   }
   $pmm->wait_for(qr/stage="running"\} 1/);
   sleep 0.5;
   kill 'TERM', $pid;
   waitpid($pid, 0);
   is($CHILD_ERROR >> 8, 5, 'TERM passed on: exit status of the command');
   is(slurp("$dir/out"), "got TERM\n", 'TERM passed on: the command got it');
   ok(
      $pmm->wait_for(qr/outcome="interrupted"[^}]*reason="signal TERM; exit status 5"/),
      'TERM passed on: interrupted'
   );
}

# INT to the process group (Ctrl-C) reaches the command once, not twice.
{
   $pmm->reset();
   my $pid = fork();
   if ( $pid == 0 ) {
      setpgrp(0, 0);
      open STDOUT, '>', "$dir/out";
      open STDERR, '>', "$dir/err";
      { no warnings; exec $EXECUTABLE_NAME, $tool, @pmm, '--quiet', $EXECUTABLE_NAME, '-e',
         'my $n = 0; $SIG{INT} = sub { $n++ }; sleep 1 while !$n; sleep 1; '
         . 'print "INT $n\n"; exit 0'; }
      POSIX::_exit(99);
   }
   $pmm->wait_for(qr/stage="running"\} 1/);
   sleep 0.5;
   kill 'INT', -$pid;
   waitpid($pid, 0);
   is(slurp("$dir/out"), "INT 1\n", 'Ctrl-C: the command got INT once');
   ok(
      $pmm->wait_for(qr/outcome="interrupted"[^}]*reason="signal INT"/),
      'Ctrl-C: interrupted'
   );
}

# TERM to the process group, as sent by timeout(1) or kill -TERM -PGID,
# reaches pt-pmm-run, the command and the PMM reporter process together.
# The reporter must still send the run record.  If it dies of the TERM
# after pt-pmm-run has told it how the run ended, nobody sends the record.
# That is a race, so the test runs several times.
{
   my $tries = 5;
   my ($killed_by_term, $recorded) = (0, 0);
   foreach my $try ( 1..$tries ) {
      $pmm->reset();
      my $pid = fork();
      if ( $pid == 0 ) {
         setpgrp(0, 0);
         open STDOUT, '>', "$dir/out";
         open STDERR, '>', "$dir/err";
         { no warnings; exec $EXECUTABLE_NAME, $tool, @pmm, '--quiet', $EXECUTABLE_NAME, '-e',
            'sleep 20'; }
         POSIX::_exit(99);
      }
      $pmm->wait_for(qr/stage="running"\} 1/);
      sleep 0.5;
      kill 'TERM', -$pid;
      waitpid($pid, 0);
      $killed_by_term++ if ($CHILD_ERROR & 127) == POSIX::SIGTERM();
      $recorded++ if $pmm->wait_for(
         qr/pt_run_info\{[^}]*outcome="interrupted"[^}]*reason="signal TERM"/
      );
   }
   is(
      $killed_by_term,
      $tries,
      'TERM to the process group: pt-pmm-run killed by TERM'
   );
   is(
      $recorded,
      $tries,
      'TERM to the process group: every run recorded as interrupted'
   );
}

# pt-pmm-run itself killed: its reporter process records the run as killed.
{
   $pmm->reset();
   my $pid = fork();
   if ( $pid == 0 ) {
      open STDOUT, '>', "$dir/out";
      open STDERR, '>', "$dir/err";
      { no warnings; exec $EXECUTABLE_NAME, $tool, @pmm, '--quiet', $EXECUTABLE_NAME, '-e',
         'sleep 3'; }
      POSIX::_exit(99);
   }
   $pmm->wait_for(qr/stage="running"\} 1/);
   kill 'KILL', $pid;
   waitpid($pid, 0);
   ok(
      $pmm->wait_for(qr/pt_run_info\{[^}]*outcome="killed"/),
      'pt-pmm-run killed: recorded as killed'
   );
   sleep 3;  # let the command, now orphaned, end
}

# #############################################################################
# Heartbeats with what the command uses.
# #############################################################################
run(@pmm, '--quiet', '--pmm-heartbeat', '1', $EXECUTABLE_NAME, '-e',
   'my $x = "x" x 20_000_000; sleep 3');
ok($pmm->wait_for(qr/pt_run_info\{[^}]*outcome="ok"/), 'heartbeat: recorded');
my @live = $pmm->pushed() =~ m/^pt_run_active\{[^}]*stage="running"\} 1$/mg;
cmp_ok(scalar @live, '>=', 2, 'heartbeat: sent while running');
SKIP: {
   skip 'memory and I/O are read on Linux only', 3 unless $OSNAME eq 'linux';
   like(
      $pmm->pushed(),
      qr/^pt_run_live_rss_bytes\{[^}]*\} \d+$/m,
      'heartbeat: memory in use'
   );
   my ($max) = $pmm->pushed() =~ m/^pt_run_max_rss_bytes\{[^}]*\} (\d+)$/m;
   cmp_ok($max || 0, '>', 20_000_000, 'run record: most memory used');
   like(
      $pmm->pushed(),
      qr/^pt_run_io_bytes\{[^}]*direction="write"\} \d+$/m,
      'run record: I/O'
   );
}

# #############################################################################
# Options and arguments.
# #############################################################################

# Everything from the command on is the command's.
run(@pmm, '--quiet', $EXECUTABLE_NAME, '-e', 'print join("|", @ARGV), "\n"',
   '--', 'a', '--quiet', '--pmm-heartbeat', '3');
is(
   $out,
   "a|--quiet|--pmm-heartbeat|3\n",
   'arguments after the command are its own'
);

# Passwords are not sent.  pt-fake is sh under a Percona Toolkit name, so
# that its DSN arguments count.
symlink('/bin/sh', "$dir/pt-fake") or die "Cannot symlink: $OS_ERROR";
run(@pmm, '--quiet', "$dir/pt-fake", '-c', 'exit 0', 'sh', '--password',
   'secret1', 'h=db1,p=secret2,D=app,t=log', '-psecret3');
ok($pmm->wait_for(qr/pt_run_info/), 'passwords: recorded');
unlike($pmm->pushed(), qr/secret/, 'passwords: not sent');
like(
   info(),
   qr/--password \*\*\* h=db1,p=\*\*\*,D=app,t=log -p\*\*\*/,
   'passwords: replaced by ***'
);
like(info(), qr/tool="pt-fake"/, 'tool: the command name, without its path');
like(info(), qr/target="db1:3306"/, 'target from the DSN');
like(info(), qr/db="app"/, 'db from the DSN');
like(info(), qr/table="log"/, 'table from the DSN');

# Any command: its own forms of secrets are not sent either.
run(@pmm, '--quiet', 'sh', '-c', 'exit 0', 'sh', '--token', 'secret4',
   'PGPASSWORD=secret5', 'mongodb://admin:secret6@m1:27018/app',
   '-H', 'Authorization: Bearer secret7', 'mysql -uroot -psecret8 -e "x"');
ok($pmm->wait_for(qr/pt_run_info/), 'any command, secrets: recorded');
unlike($pmm->pushed(), qr/secret\d/, 'any command, secrets: not sent');
like(info(), qr/target="m1:27018"/, 'any command: target from a URI');
like(info(), qr/db="app"/, 'any command: db from a URI');

# --pmm-tool names the run.
run(@pmm, '--quiet', '--pmm-tool', 'nightly-backup', 'sh', '-c', 'exit 0');
ok($pmm->wait_for(qr/pt_run_info/), '--pmm-tool: recorded');
like(info(), qr/tool="nightly-backup"/, '--pmm-tool: tool label');
like(info(), qr/command="sh -c 'exit 0'"/, '--pmm-tool: command unchanged');

run(@pmm, '--quiet', '--pmm-command', 'none', '--pmm-target', 'db1-mysql',
   'sh', '-c', 'exit 0');
ok($pmm->wait_for(qr/pt_run_info/), '--pmm-command none: recorded');
unlike(info(), qr/command=/, '--pmm-command none: no command line');
like(info(), qr/service_name="db1-mysql"/, '--pmm-target: service_name');

# Without --pmm-push, it only runs the command.
run('--no-pmm-push', 'sh', '-c', 'echo plain; exit 4');
is($status >> 8, 4, '--no-pmm-push: exit status of the command');
is($out, "plain\n", '--no-pmm-push: output of the command');
sleep 0.5;
is($pmm->pushed(), '', '--no-pmm-push: nothing sent');

# No PMM client: the command runs anyway.
run('--pmm-agent-url', 'http://127.0.0.1:9', 'sh', '-c', 'echo runs; exit 0');
is($status, 0, 'no PMM client: exit status 0');
is($out, "runs\n", 'no PMM client: the command ran');
like(
   $err,
   qr/This run will not be reported to PMM/,
   'no PMM client: says so'
);

# The config files of every Percona Toolkit tool: percona-toolkit.conf, then
# the tool's own.
{
   my $home = tempdir(CLEANUP => 1);
   my $conf = sub {
      my ( $file, $text ) = @_;
      open my $fh, '>', "$home/$file" or die $OS_ERROR;
      print $fh $text;
      close $fh;
   };
   local $ENV{HOME} = $home;

   $conf->('.percona-toolkit.conf', "pmm-tool=global\npmm-target=db1-mysql\n");
   $conf->('.pt-pmm-run.conf', "pmm-tool=own\n");
   run(@pmm, '--quiet', 'sh', '-c', 'exit 0');
   ok($pmm->wait_for(qr/pt_run_info/), 'config: recorded');
   like(
      info(),
      qr/service_name="db1-mysql"/,
      'config: percona-toolkit.conf is read'
   );
   like(
      info(),
      qr/tool="own"/,
      'config: pt-pmm-run.conf wins over percona-toolkit.conf'
   );

   # percona-toolkit.conf is for all the tools: an option that pt-pmm-run
   # does not have must not stop the command.
   $conf->('.percona-toolkit.conf', "host=db1\nuser me\npmm-tool=global\n");
   $conf->('.pt-pmm-run.conf', "");
   $pmm->reset();
   run(@pmm, 'sh', '-c', 'echo ran');
   is($status, 0, 'config: unknown option in percona-toolkit.conf: no error');
   is($out, "ran\n", 'config: unknown option: the command is run');
   like(
      $err,
      qr/ignoring option host in \S+percona-toolkit\.conf/,
      'config: unknown option: warning'
   );
   ok($pmm->wait_for(qr/pt_run_info/), 'config: unknown option: recorded');
   like(
      info(),
      qr/tool="global"/,
      'config: unknown option: the known ones are used'
   );

   $conf->('.percona-toolkit.conf', "no-pmm-push\n");
   run('sh', '-c', 'echo ran');
   is("$out$err", "ran\n", 'config: a --no option is known');

   $conf->('.percona-toolkit.conf', "--\nh=db1,D=x\n");
   run(@pmm, '--quiet', 'sh', '-c', 'echo ran');
   is("$out$err", "ran\n", 'config: arguments after -- are not the command');

   # In its own file, it is an error, as in the other tools.
   $conf->('.percona-toolkit.conf', "");
   $conf->('.pt-pmm-run.conf', "host=db1\n");
   run(@pmm, 'sh', '-c', 'echo ran');
   isnt($status, 0, 'config: unknown option in pt-pmm-run.conf: error');
   like($err, qr/Unknown option: host/, 'config: own file: says so');
   unlike($out, qr/^ran$/m, 'config: own file: the command is not run');

   $conf->('.percona-toolkit.conf', "host=db1\n");
   $conf->('.pt-pmm-run.conf', "");
   run('--config', "$home/.pt-pmm-run.conf", @pmm, '--quiet', 'sh', '-c',
      'echo ran');
   is($out, "ran\n", 'config: --config reads only the file given');
}

# --dry-run shows what would be sent, runs nothing and sends nothing.
run('--dry-run', @pmm, '--pmm-target', 'db1-mysql', '--', 'sh', '-c',
   "touch $dir/ran", 'sh', '--password=secret9');
is($status, 0, '--dry-run: exit status 0');
is($err, '', '--dry-run: no errors');
ok(!-e "$dir/ran", '--dry-run: the command is not run');
like(
   $out,
   qr/^# Command line sent to PMM: sh -c .* --password=\*\*\*$/m,
   '--dry-run: shows the redacted command line'
);
like(
   $out,
   qr/^# Send to: \Q@{[ $pmm->push_url() ]}\E$/m,
   '--dry-run: shows where to'
);
like(
   $out,
   qr/^pt_run_active\{[^}]*stage="running"\} 1$/m,
   '--dry-run: shows the heartbeat'
);
like(
   $out,
   qr/^pt_run_info\{[^}]*service_name="db1-mysql"[^}]*outcome="ok"/m,
   '--dry-run: shows the run record'
);
unlike($out, qr/secret9/, '--dry-run: no secrets');
sleep 0.5;
is($pmm->pushed(), '', '--dry-run: nothing sent');

run('--dry-run', '--pmm-agent-url', 'http://127.0.0.1:9', 'no-such-command');
is($status, 0, '--dry-run, no PMM client: exit status 0');
like(
   $out,
   qr/^# Not reported now: no PMM client found/m,
   '--dry-run, no PMM client: says so'
);
like(
   $out,
   qr/^# Command not found: no-such-command$/m,
   '--dry-run: says that the command is not found'
);

run('--dry-run', '--no-pmm-push', 'sh', '-c', 'exit 0');
isnt($status, 0, '--dry-run with --no-pmm-push: error');

run(@pmm);
isnt($status, 0, 'no command: error');
like($out . $err, qr/No command given/, 'no command: says so');

# #############################################################################
# Target, db and table from the command's arguments.
# #############################################################################
my @cases = (
   [ ["h=db1,P=3307,D=d,t=t1"],              'db1:3307',  'd',     't1'  ],
   [ [qw(--host db2 --port 3310 --database x)], 'db2:3310',  'x',     undef ],
   [ ["--dest", "h=z,D=a,t=b", "--source", "h=a,D=b,t=c"], 'a:3306', 'b',    'c'   ],
   [ ['--where', 't=5', 'D=x,t=y'],             'localhost', 'x',     'y'   ],
   [ [qw(-hfoo -P 3999)],                       'foo:3999',  undef,   undef ],
   [ [qw(--databases pt_ck)],                   'localhost', 'pt_ck', undef ],
   [ [qw(--tables app.log --host h1)],          'h1:3306',   'app',   'log' ],
   [ ['h=db1,p=a\,b,D=x'],                      'db1:3306',  'x',     undef ],
   [ ["h=127.0.0.1,P=3307,s=1"],              '127.0.0.1:3307', undef, undef ],
);
foreach my $case ( @cases ) {
   my ($args, $target, $db, $table) = @$case;
   my $dsn = pt_pmm_run::dsn_from_args(@$args);
   is_deeply(
      [ PMMReporter::dsn_target($dsn), $dsn->{D}, $dsn->{t} ],
      [ $target, $db, $table ],
      "target of @$args",
   );
}
is(
   pt_pmm_run::dsn_from_args(qw(/var/log/slow.log --limit 10)),
   undef,
   'no target without a server, database or table'
);
is(
   pt_pmm_run::dsn_from_args("--databases", "a,b"),
   undef,
   'no db with more than one database'
);

# Any command: by its family, else long options and URIs only.  (qw()
# lists below hold DSNs and host lists, with commas.)
no warnings 'qw';
my @targets = (
   [ [qw(pt-archiver --source h=db1,D=app,t=log)], 'db1:3306', 'app', 'log' ],
   [ [qw(mysqldump --host db2 app)],               'db2:3306', undef, undef ],
   [ [qw(xtrabackup --backup --host=db3 --port=3307)], 'db3:3307', undef, undef ],
   [ [qw(mysqlsh mysqlx://root@db4/world)],         'db4:33060', 'world', undef ],
   [ [qw(psql -h pg1 -p 5433 -U app -d sales)],    'pg1:5433', 'sales', undef ],
   [ [qw(pg_dump --host=pg2 --dbname=hr)],          'pg2:5432', 'hr',    undef ],
   [ [qw(psql postgresql://u@pg3/app)],             'pg3:5432', 'app',   undef ],
   [ [qw(psql -d app)],                             'localhost', 'app',  undef ],
   [ [qw(mongosh --host rs0/m1:27019,m2:27017 --db app)], 'm1:27019', 'app', undef ],
   [ [qw(mongodump -h m2 -d app)],                  'm2:27017', 'app',   undef ],
   [ [qw(mongodump --uri mongodb+srv://u:p@cl.example.net/app)], 'cl.example.net', 'app', undef ],
   [ [qw(backup.sh --host db9 --port 3310 --database app)], 'db9:3310', 'app', undef ],
   [ [qw(backup.sh --host db9)],                     'db9',      undef,   undef ],
   [ [qw(backup.sh --database app)],                 undef,      'app',   undef ],
);
foreach my $case ( @targets ) {
   my ($cmd, $target, $db, $table) = @$case;
   my $where = pt_pmm_run::target_from_args(@$cmd) || {};
   is_deeply(
      [ @{$where}{qw(target db table)} ],
      [ $target, $db, $table ],
      "target of @$cmd",
   );
}
foreach my $cmd (
   [qw(df -h /data)], [qw(sort -S 1G -T /tmp f)], [qw(sh -c exit h=db1,D=x)],
) {
   is(pt_pmm_run::target_from_args(@$cmd), undef, "no target for @$cmd");
}

# #############################################################################
# Secrets in the command line.
# #############################################################################
my @secrets = (
   [ [qw(mysql -uroot -pS -h db1)],           'mysql -uroot -p*** -h db1' ],
   [ [qw(mysql -p app)],                      'mysql -p app' ],
   [ [qw(mysqldump --password app)],          'mysqldump --password app' ],
   [ [qw(mysqldump --password=S app)],        'mysqldump --password=*** app' ],
   [ [qw(pt-table-sync -p S h=a,p=S)],        'pt-table-sync -p *** h=a,p=***' ],
   [ [qw(pt-duplicate-key-checker --ask-pass --key-types fuk h=a)],
     'pt-duplicate-key-checker --ask-pass --key-types fuk h=a' ],
   [ [qw(psql -h pg1 -p 5433 -U app)],        'psql -h pg1 -p 5433 -U app' ],
   [ [qw(psql --no-password -d app)],         'psql --no-password -d app' ],
   [ [qw(mongosh -u admin -p S)],             'mongosh -u admin -p ***' ],
   [ [qw(curl -u admin:S x)],                 'curl -u admin:*** x' ],
   [ [qw(curl -uadmin:S --user=a:S x)],       'curl -uadmin:*** --user=a:*** x' ],
   [ ['curl', '-H', 'Authorization: Bearer S', '--header=X-Api-Key: S'],
     "curl -H 'Authorization: ***' '--header=X-Api-Key: ***'" ],
   [ [qw(curl https://S@github.com/x?token=S&a=1)],
     "curl 'https://***\@github.com/x?token=***&a=1'" ],
   [ [qw(psql postgresql://app:S@pg1/app)],   'psql postgresql://app:***@pg1/app' ],
   [ [qw(env PGPASSWORD=S MYSQL_PWD=S AWS_SECRET_ACCESS_KEY=S DB_PASS=S X=1 psql)],
     'env PGPASSWORD=*** MYSQL_PWD=*** AWS_SECRET_ACCESS_KEY=*** DB_PASS=*** X=1 psql' ],
   [ [qw(job --token S --api-key=S --db-password S --ssh-passphrase S -v)],
     'job --token *** --api-key=*** --db-password *** --ssh-passphrase *** -v' ],
   [ [qw(java -Dpassword=S -jar x.jar)],      'java -Dpassword=*** -jar x.jar' ],
   [ ['bash', '-c', 'mysql -uroot -pS -e "x" && curl -u u:S y'],
     q{bash -c 'mysql -uroot -p*** -e "x" && curl -u u:*** y'} ],
   [ ['bash', '-c', q{curl -H "Authorization: Bearer S" -H 'Cookie: a=S' x}],
     q{bash -c 'curl -H "Authorization: ***" -H '\''Cookie: ***'\'' x'} ],
   [ ['bash', '-c', 'MYSQL_PWD=S mysql -h db1 && echo done'],
     q{bash -c 'MYSQL_PWD=*** mysql -h db1 && echo done'} ],
);
foreach my $case ( @secrets ) {
   my ($cmd, $want) = @$case;
   is(pt_pmm_run::redact_command($cmd->[0], @$cmd), $want, "redacted: @$cmd");
}

# Secrets in the options of programs the documentation names: xtrabackup
# and xbcloud keys, and MySQL Shell URIs without a scheme
# (user:password@host), and the login cookie of pmm-dump.
my @known_secrets = (
   [ [qw(pmm-dump export --pmm-cookie=S --dump-qan)],
     'pmm-dump export --pmm-cookie=*** --dump-qan' ],
   [ [qw(pmm-dump export --pmm-cookie S --dump-qan)],
     'pmm-dump export --pmm-cookie *** --dump-qan' ],
   [ [qw(env PMM_COOKIE=S pmm-dump export)],
     'env PMM_COOKIE=*** pmm-dump export' ],
   [ [qw(curl --cookie a=S --cookie-jar /tmp/jar http://h/)],
     'curl --cookie *** --cookie-jar /tmp/jar http://h/' ],
   [ [qw(xtrabackup --backup --encrypt=AES256 --encrypt-key=S)],
     'xtrabackup --backup --encrypt=AES256 --encrypt-key=***' ],
   [ [qw(xtrabackup --backup --encrypt=AES256 --encrypt-key S)],
     'xtrabackup --backup --encrypt=AES256 --encrypt-key ***' ],
   [ [qw(xtrabackup --prepare --transition-key=S)],
     'xtrabackup --prepare --transition-key=***' ],
   [ [qw(xtrabackup --backup --generate-transition-key --transition-key S)],
     'xtrabackup --backup --generate-transition-key --transition-key ***' ],
   [ [qw(xbcloud put --storage=swift --swift-key=S backup)],
     'xbcloud put --storage=swift --swift-key=*** backup' ],
   [ [qw(mysqlsh --uri root:S@db1:3306)],
     'mysqlsh --uri root:***@db1:3306' ],
   [ [qw(mysqlsh --uri=root:S@db1:3306)],
     'mysqlsh --uri=root:***@db1:3306' ],
   [ [qw(mysqlsh root:S@db1:3306)],
     'mysqlsh root:***@db1:3306' ],
   [ [qw(mysqlsh -- util dump-instance /backup --uri=root:S@db1)],
     'mysqlsh -- util dump-instance /backup --uri=root:***@db1' ],
   [ [qw(mysqlsh root:S@(/tmp/mysql.sock))],
     "mysqlsh 'root:***\@(/tmp/mysql.sock)'" ],
   [ [qw(mysqladmin -uroot password S)],
     'mysqladmin -uroot password ***' ],
   [ [qw(mysqladmin password -u root S)],
     'mysqladmin password -u root ***' ],
   [ [qw(mysqladmin -h db1 status)],
     'mysqladmin -h db1 status' ],
   [ ['bash', '-c', 'mysqladmin password S && echo done'],
     q{bash -c 'mysqladmin password *** && echo done'} ],
   [ ['mysql', '-e', 'ALTER USER u IDENTIFIED BY "S S"'],
     q{mysql -e 'ALTER USER u IDENTIFIED BY '\\''***'\\'''} ],
   [ ['mysql', '-e', 'CREATE USER u IDENTIFIED WITH sha2 BY "S"'],
     q{mysql -e 'CREATE USER u IDENTIFIED WITH sha2 BY '\\''***'\\'''} ],
   [ ['mysql', '-e', 'SET PASSWORD FOR u = "S"'],
     q{mysql -e 'SET PASSWORD FOR u = '\\''***'\\'''} ],
   [ ['psql', '-c', 'ALTER ROLE u PASSWORD "S"'],
     q{psql -c 'ALTER ROLE u PASSWORD '\\''***'\\'''} ],
   [ ['mongosh', '--eval', 'db.auth("a", "S")'],
     q{mongosh --eval 'db.auth("a", '\\''***'\\'')'} ],
   [ ['mysql', '-e', 'SELECT "a" FROM t'],
     q{mysql -e 'SELECT "a" FROM t'} ],
   [ [qw(docker run mysql:8.0@sha256:abc)],
     'docker run mysql:8.0@sha256:abc' ],
);
foreach my $case ( @known_secrets ) {
   my ($cmd, $want) = @$case;
   is(
      pt_pmm_run::redact_command($cmd->[0], @$cmd),
      $want,
      "redacted: @$cmd"
   );
}

# #############################################################################
# The file alone is enough, as when downloaded with wget: no toolkit lib/,
# and neither of the optional modules JSON::PP and IO::Socket::SSL.
# #############################################################################
{
   my $alone = tempdir(CLEANUP => 1);
   system('cp', $tool, "$alone/pt-pmm-run") == 0 or die "Cannot copy $tool";
   foreach my $pm ( qw(JSON/PP.pm IO/Socket/SSL.pm) ) {
      my ($subdir) = "$alone/hide/$pm" =~ m{^(.*)/};
      system('mkdir', '-p', $subdir) == 0 or die "Cannot mkdir $subdir";
      open my $fh, '>', "$alone/hide/$pm" or die $OS_ERROR;
      print $fh "die qq{$pm is hidden for this test\\n};\n";
      close $fh;
   }
   local $ENV{PERL5LIB} = "$alone/hide";
   local $ENV{PERL5OPT};
   local $ENV{PERCONA_TOOLKIT_BRANCH};
   delete $ENV{PERCONA_TOOLKIT_BRANCH};
   $pmm->reset();
   my $output = `cd $alone && $EXECUTABLE_NAME ./pt-pmm-run --quiet --pmm-agent-url @{[ $pmm->agent_url() ]} sh -c 'echo alone' 2>&1`;
   is($CHILD_ERROR, 0, 'one file: exit status 0');
   is($output, "alone\n", 'one file: the command ran, no errors');
   ok(
      $pmm->wait_for(qr/pt_run_info\{[^}]*node_name="test-node"[^}]*outcome="ok"/),
      'one file: run recorded (pmm-agent status read without JSON::PP)'
   );
}

$pmm->stop();
done_testing;
