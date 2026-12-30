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
require VersionParser;

# #############################################################################
# PT-2510: pt-online-schema-change socket support
#
# When pt-osc runs against a server that is itself a replica, the PT-2305
# check calls get_source_dsn(), which builds a DSN for the host/port reported
# by SHOW REPLICA STATUS and opens a *second* connection to the source, using
# the same credentials (and socket) as the original connection. If the user
# authenticates on the replica with credentials the source does not accept
# (unix_socket / auth_socket plugin, or simply an account that only exists on
# the replica), that second connection fails with "Access denied" and the
# whole run is aborted, although the user never asked to connect to the
# source. 3.7.0 did not do this.
#
# Expected behavior:
#   - --recursion-method=none: the source is not contacted at all.
#   - otherwise: a failed connection to the source produces a warning and the
#     replication safety check is skipped; the tool does not die.
#   - --force: the check is skipped, no warning.
#   - the check itself still works when the source is reachable.
# #############################################################################

my $dp = new DSNParser(opts=>$dsn_opts);
my $sb = new Sandbox(basedir => '/tmp', DSNParser => $dp);
my $source_dbh   = $sb->get_dbh_for('source');
my $replica1_dbh = $sb->get_dbh_for('replica1');
my $replica2_dbh = $sb->get_dbh_for('replica2');

if ( !$source_dbh ) {
   plan skip_all => 'Cannot connect to sandbox source';
}
elsif ( !$replica1_dbh ) {
   plan skip_all => 'Cannot connect to sandbox replica1';
}
elsif ( !$replica2_dbh ) {
   plan skip_all => 'Cannot connect to sandbox replica2';
}

my $vp        = VersionParser->new($replica1_dbh);
my $is_maria  = $vp->flavor() =~ m/maria/i;

my @args      = qw(--set-vars innodb_lock_wait_timeout=3);
my $sample    = "t/pt-online-schema-change/samples";
my $user      = 'pt_2510';
my $pass      = 'pt_2510_pass';
my $replica1_dsn = "h=127.0.0.1,P=12346,u=$user,p=$pass,s=1";
my $msandbox_replica1_dsn = 'h=127.0.0.1,P=12346,u=msandbox,p=msandbox,s=1';
my ($output, $exit);

# msandbox cannot create accounts or grant privileges: run such statements
# as root through the sandbox "use" script, like privs.t does.
# Returns true on success.
sub replica1_root {
   my ($sql) = @_;
   my $out = `/tmp/12346/use -u root -e "$sql" 2>&1`;
   my $ok  = !($? >> 8);
   diag($out) if $out;
   return $ok;
}

my $source_warning = qr/Could not connect to source P=12345,h=127\.0\.0\.1.*skipping this check/s;

$sb->load_file('source', "$sample/basic_no_fks_innodb.sql");

diag("Test started");
# Make sure that, if the tool did reach the source, the replication safety
# check would fail: this way a passing run proves the check was skipped,
# not that it passed.
my ($orig_binlog_format) = $source_dbh->selectrow_array(
   q{SELECT @@global.binlog_format});
$source_dbh->do("SET GLOBAL binlog_format = 'ROW'");

# The account exists on replica1 and (via replica1's binary log) on
# replica2, but NOT on the source. This is the portable equivalent of the
# reporter's unix_socket root user: the replica accepts the credentials,
# the source rejects them.
replica1_root("CREATE USER '$user'\@'%' IDENTIFIED BY '$pass'; "
   . "GRANT ALL PRIVILEGES ON *.* TO '$user'\@'%'");
wait_until(
   sub {
      my $rows = $replica2_dbh->selectall_arrayref(
         "SELECT user FROM mysql.user WHERE user='$user'");
      return @$rows;
   }
);

my $source_users = $source_dbh->selectall_arrayref(
   "SELECT user FROM mysql.user WHERE user='$user'");
is_deeply(
   $source_users,
   [],
   "User $user does not exist on the source"
);

# #############################################################################
# 1. --recursion-method=none (reporter's command line): the source must not
#    be contacted at all.
# #############################################################################
($output, $exit) = full_output(
   sub { pt_online_schema_change::main(@args, "$replica1_dsn,D=pt_osc,t=t",
      '--alter', 'ENGINE=InnoDB', '--execute',
      '--recursion-method=none') },
   stderr => 1,
);

is(
   $exit,
   0,
   '--recursion-method=none: exit 0 with replica-only credentials'
) or diag($output);

like(
   $output,
   qr/Successfully altered `pt_osc`.`t`/,
   '--recursion-method=none: table altered'
) or diag($output);

unlike(
   $output,
   qr/Access denied|Cannot connect to MySQL/,
   '--recursion-method=none: no attempt to connect to the source'
) or diag($output);

unlike(
   $output,
   $source_warning,
   '--recursion-method=none: no source connection warning'
) or diag($output);

# #############################################################################
# 2. Default --recursion-method: the source cannot be reached with these
#    credentials. The tool must warn and continue, not die.
# #############################################################################
($output, $exit) = full_output(
   sub { pt_online_schema_change::main(@args, "$replica1_dsn,D=pt_osc,t=t",
      '--alter', 'ENGINE=InnoDB', '--execute') },
   stderr => 1,
);

is(
   $exit,
   0,
   'Default recursion: exit 0 when the source rejects the credentials'
) or diag($output);

like(
   $output,
   $source_warning,
   'Default recursion: warning about skipped replication safety check'
) or diag($output);

like(
   $output,
   qr/Successfully altered `pt_osc`.`t`/,
   'Default recursion: table altered'
) or diag($output);

unlike(
   $output,
   qr/running with binary log format/,
   'Default recursion: binlog_format check was skipped, not evaluated'
) or diag($output);

# #############################################################################
# 3. --force: the check is skipped silently.
# #############################################################################
($output, $exit) = full_output(
   sub { pt_online_schema_change::main(@args, "$replica1_dsn,D=pt_osc,t=t",
      '--alter', 'ENGINE=InnoDB', '--execute', '--force') },
   stderr => 1,
);

is(
   $exit,
   0,
   '--force: exit 0 with replica-only credentials'
) or diag($output);

unlike(
   $output,
   $source_warning,
   '--force: no source connection warning'
) or diag($output);

like(
   $output,
   qr/Successfully altered `pt_osc`.`t`/,
   '--force: table altered'
) or diag($output);

# #############################################################################
# 4. Control: when the source IS reachable, the PT-2305 check still runs
#    and stops the tool because the source uses binlog_format=ROW.
# #############################################################################
($output, $exit) = full_output(
   sub { pt_online_schema_change::main(@args,
      "$msandbox_replica1_dsn,D=pt_osc,t=t",
      '--alter', 'ENGINE=InnoDB', '--execute') },
   stderr => 1,
);

is(
   $exit,
   3,
   'Reachable source: replication safety check still enforced'
) or diag($output);

like(
   $output,
   qr/running with binary log format ROW.*Exiting\./s,
   'Reachable source: binlog_format error printed'
) or diag($output);

# Drop the account on replica1, with binary logging, so it goes away on
# replica2 as well.
replica1_root("DROP USER '$user'\@'%'");
wait_until(
   sub {
      my $rows = $replica2_dbh->selectall_arrayref(
         "SELECT user FROM mysql.user WHERE user='$user'");
      return !@$rows;
   }
);

# #############################################################################
# 5. Real socket authentication, as in the bug report:
#    --host=localhost --socket=... without --user/--password, the OS user is
#    authenticated by the unix_socket (MariaDB) or auth_socket (MySQL)
#    plugin on replica1 only.
# #############################################################################
SKIP: {
   my $os_user = getpwuid($EUID);
   my ($socket) = $replica1_dbh->selectrow_array('SELECT @@socket');

   skip 'Cannot determine OS user or replica1 socket', 4
      unless $os_user && $socket && -S $socket;

   skip "OS user $os_user already exists as a MySQL account", 4
      if @{ $replica1_dbh->selectall_arrayref(
         "SELECT user FROM mysql.user WHERE user=?", {}, $os_user) };

   my $plugin = $is_maria ? 'unix_socket' : 'auth_socket';
   my ($plugin_status) = $replica1_dbh->selectrow_array(
      'SELECT plugin_status FROM information_schema.plugins '
      . 'WHERE plugin_name = ?', {}, $plugin);
   my $installed_plugin = 0;
   if ( !$plugin_status ) {
      $installed_plugin = replica1_root(
         "INSTALL PLUGIN $plugin SONAME '$plugin.so'");
      ($plugin_status) = $replica1_dbh->selectrow_array(
         'SELECT plugin_status FROM information_schema.plugins '
         . 'WHERE plugin_name = ?', {}, $plugin);
   }

   skip "$plugin authentication plugin is not available", 4
      unless ($plugin_status || '') eq 'ACTIVE';

   my $identified = $is_maria ? 'IDENTIFIED VIA unix_socket'
                              : 'IDENTIFIED WITH auth_socket';

   # Create the socket user on replica1 only.
   replica1_root("SET SESSION sql_log_bin = 0; "
      . "CREATE USER '$os_user'\@'localhost' $identified; "
      . "GRANT ALL PRIVILEGES ON *.* TO '$os_user'\@'localhost'");

   # No u= and p=: DBD::mysql connects as the OS user, like `mysql` does.
   my $socket_dsn = "h=localhost,S=$socket";

   # Sanity check: socket authentication works on replica1.
   my $socket_dbh = eval {
      $dp->get_dbh($dp->get_cxn_params($dp->parse($socket_dsn)),
         { AutoCommit => 1, PrintError => 0, RaiseError => 1 });
   };
   ok(
      $socket_dbh,
      "Socket authentication as $os_user works on replica1"
   ) or diag($EVAL_ERROR);
   $socket_dbh->disconnect() if $socket_dbh;

   ($output, $exit) = full_output(
      sub { pt_online_schema_change::main(@args, "$socket_dsn,D=pt_osc,t=t",
         '--alter', 'ENGINE=InnoDB', '--execute',
         '--set-vars', 'sql_log_bin=0',
         '--recursion-method', 'none',
         '--pause-file', '/tmp/pt-2510.pause') },
      stderr => 1,
   );

   is(
      $exit,
      0,
      'Socket auth, --recursion-method=none: exit 0'
   ) or diag($output);

   like(
      $output,
      qr/Successfully altered `pt_osc`.`t`/,
      'Socket auth, --recursion-method=none: table altered'
   ) or diag($output);

   unlike(
      $output,
      qr/Access denied|Cannot connect to MySQL/,
      'Socket auth, --recursion-method=none: no connection to the source'
   ) or diag($output);

   # Only --recursion-method=none is tested with a real socket user: with
   # default recursion, replica2 discovery would also fail for a user that
   # exists only on replica1. The "warn and continue" path for the source
   # connection is covered with password authentication in section 2.

   replica1_root("SET SESSION sql_log_bin = 0; "
      . "DROP USER '$os_user'\@'localhost'");

   if ( $installed_plugin ) {
      replica1_root("UNINSTALL PLUGIN $plugin");
   }
}

# #############################################################################
# 6. Replica discovery messages.
#    --recursion-method is an array option, so the value must be checked
#    element by element: comparing the array reference with 'none' was
#    always true, and the tool printed "No replicas found" even with
#    --recursion-method=none (visible in the PT-2510 report).
# #############################################################################
my $replica_name = qr/(?:replica|slave)s/;

# replica1 has a replica (replica2), so "none" must be the only reason the
# tool does not report it. The source check is skipped by "none", so the
# binlog_format=ROW on the source does not stop the tool.
foreach my $method ( qw(none NONE) ) {
   ($output, $exit) = full_output(
      sub { pt_online_schema_change::main(@args,
         "$msandbox_replica1_dsn,D=pt_osc,t=t",
         '--alter', 'ENGINE=InnoDB', '--execute',
         "--recursion-method=$method") },
      stderr => 1,
   );

   is(
      $exit,
      0,
      "--recursion-method=$method: exit 0"
   ) or diag($output);

   like(
      $output,
      qr/Ignoring all $replica_name because --recursion-method=none was specified/,
      "--recursion-method=$method: replicas are reported as ignored"
   ) or diag($output);

   unlike(
      $output,
      qr/No $replica_name found/,
      "--recursion-method=$method: no 'No replicas found' message"
   ) or diag($output);
}

# replica2 has no replicas: with the default recursion method the tool must
# say so. --force skips the source check (replica2's source is replica1).
my $msandbox_replica2_dsn = 'h=127.0.0.1,P=12347,u=msandbox,p=msandbox,s=1';

($output, $exit) = full_output(
   sub { pt_online_schema_change::main(@args,
      "$msandbox_replica2_dsn,D=pt_osc,t=t",
      '--alter', 'ENGINE=InnoDB', '--execute', '--force') },
   stderr => 1,
);

is(
   $exit,
   0,
   'Default recursion on a server without replicas: exit 0'
) or diag($output);

like(
   $output,
   qr/No $replica_name found\.  See --recursion-method if host \S+ has $replica_name\./,
   "Default recursion on a server without replicas: 'No replicas found' message"
) or diag($output);

unlike(
   $output,
   qr/Ignoring all $replica_name/,
   "Default recursion on a server without replicas: replicas are not reported as ignored"
) or diag($output);

# #############################################################################
# Done.
# #############################################################################
$source_dbh->do("SET GLOBAL binlog_format = '${orig_binlog_format}'");
$sb->wipe_clean($source_dbh);
ok($sb->ok(), "Sandbox servers") or BAIL_OUT(__FILE__ . " broke the sandbox");
done_testing;
