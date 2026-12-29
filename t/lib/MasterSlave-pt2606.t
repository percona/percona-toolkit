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

use MasterSlave;
use DSNParser;
use OptionParser;
use Quoter;

{
   package PT2606Dbh;

   sub new {
      my ( $class, %args ) = @_;
      return bless { %args, disconnected => 0 }, $class;
   }

   sub selectcol_arrayref {
      my ( $self ) = @_;
      return [ @{$self->{dsns}} ];
   }

   sub disconnect {
      my ( $self ) = @_;
      $self->{disconnected}++;
   }
}

{
   package PT2606Cxn;

   sub new {
      my ( $class, %args ) = @_;
      return bless { dsn => $args{dsn}, dbh => PT2606Dbh->new(dsns => []) }, $class;
   }

   sub connect {
      my ( $self ) = @_;
      return $self->{dbh};
   }
}

# Only the options and DSN parts that get_cxn_from_dsn_table() uses.
sub new_opts {
   my $o = new OptionParser(description => 'MasterSlave');
   $o->_parse_specs(
      { spec => 'replica-user=s',     group => 'default', desc => 'Replica user' },
      { spec => 'replica-password=s', group => 'default', desc => 'Replica password' },
      { spec => 'ask-pass',           group => 'default', desc => 'Prompt for a password' },
   );
   @ARGV = @_;
   $o->get_opts();
   return $o;
}

my $o  = new_opts();
my $dp = new DSNParser(opts => [
   { key => 'D', desc => 'Database',  dsn => 'database',                copy => 1 },
   { key => 'F', desc => 'Defaults',  dsn => 'mysql_read_default_file', copy => 1 },
   { key => 'h', desc => 'Host',      dsn => 'host',                    copy => 1 },
   { key => 'p', desc => 'Password',  dsn => 'password',                copy => 1 },
   { key => 'P', desc => 'Port',      dsn => 'port',                    copy => 1 },
   { key => 'S', desc => 'Socket',    dsn => 'mysql_socket',            copy => 1 },
   { key => 't', desc => 'Table' },
   { key => 'u', desc => 'User',      dsn => 'user',                    copy => 1 },
]);
my $ms = new MasterSlave(
   OptionParser => $o,
   DSNParser    => $dp,
   Quoter       => new Quoter(),
);

my $dsn_tbl_dbh = PT2606Dbh->new(dsns => [ 'h=10.0.0.2', 'h=10.0.0.3' ]);
my $made_cxns   = 0;
my $make_cxn    = sub {
   my ( %args ) = @_;
   $made_cxns++;
   if ( !$args{parent} ) {
      my $cxn = PT2606Cxn->new(%args);
      $cxn->{dbh} = $dsn_tbl_dbh;
      return $cxn;
   }
   return PT2606Cxn->new(%args);
};

my %args = (
   dsn_table_dsn => 'h=127.0.0.1,D=test,t=dsns',
   make_cxn      => $make_cxn,
   parent        => 1,
);

my $replicas = $ms->get_cxn_from_dsn_table(%args);
is(
   scalar @$replicas,
   2,
   'First load returns both replicas'
);
ok(
   !defined $replicas->[0]->{dsn}->{P} && !defined $replicas->[0]->{dsn}->{u},
   'Replica DSN has no P or u'
);
my $cxns_after_first_load = $made_cxns;

my $reloaded;
eval {
   $reloaded = $ms->get_cxn_from_dsn_table(%args, replicas => $replicas);
};
is(
   $EVAL_ERROR,
   '',
   'Reloading the DSN table does not die on undef DSN parts (PT-2606)'
);

is_deeply(
   [ map { "$_" } @$reloaded ],
   [ map { "$_" } @$replicas ],
   'Reloading reuses the known replica connections'
);
is(
   $made_cxns,
   $cxns_after_first_load,
   'Reloading does not make new replica connections'
);
is(
   $replicas->[0]->{dbh}->{disconnected} + $replicas->[1]->{dbh}->{disconnected},
   0,
   'Reloading does not disconnect the known replicas'
);

$dsn_tbl_dbh->{dsns} = [ 'h=10.0.0.3' ];
eval {
   $reloaded = $ms->get_cxn_from_dsn_table(%args, replicas => $replicas);
};
is(
   $EVAL_ERROR,
   '',
   'Reloading after a replica is removed does not die'
);
is(
   scalar @$reloaded,
   1,
   'Removed replica is not returned'
);
is(
   "$reloaded->[0]",
   "$replicas->[1]",
   'Remaining replica connection is reused'
);
is(
   $replicas->[0]->{dbh}->{disconnected},
   1,
   'Removed replica is disconnected'
);
is(
   $replicas->[1]->{dbh}->{disconnected},
   0,
   'Remaining replica is not disconnected'
);

$dsn_tbl_dbh->{dsns} = [ 'h=10.0.0.3,P=3307' ];
$reloaded = $ms->get_cxn_from_dsn_table(%args, replicas => [ $replicas->[1] ]);
isnt(
   "$reloaded->[0]",
   "$replicas->[1]",
   'Replica with a newly set port gets a new connection'
);
is(
   $replicas->[1]->{dbh}->{disconnected},
   1,
   'Replica with the old port is disconnected'
);

# Replicas on one host that differ only by socket are different replicas
$dsn_tbl_dbh->{dsns} = [ 'h=localhost,S=/tmp/r1.sock', 'h=localhost,S=/tmp/r2.sock' ];
$replicas = $ms->get_cxn_from_dsn_table(%args);
$reloaded = $ms->get_cxn_from_dsn_table(%args, replicas => $replicas);
is_deeply(
   [ map { "$_" } @$reloaded ],
   [ map { "$_" } @$replicas ],
   'Reloading keeps replicas that differ only by socket apart'
);
is(
   $replicas->[0]->{dbh}->{disconnected} + $replicas->[1]->{dbh}->{disconnected},
   0,
   'Reloading does not disconnect replicas that differ only by socket'
);

# With --ask-pass, Cxn stores the typed password in the replica's DSN
my $o_ask = new_opts(qw(--ask-pass));
my $ms_ask = new MasterSlave(
   OptionParser => $o_ask,
   DSNParser    => $dp,
   Quoter       => new Quoter(),
);

$dsn_tbl_dbh->{dsns} = [ 'h=10.0.0.2,P=3306,u=hb', 'h=10.0.0.3,P=3306,u=hb' ];
$replicas = $ms_ask->get_cxn_from_dsn_table(%args);
$_->{dsn}->{p} = 'typed' for @$replicas;
$cxns_after_first_load = $made_cxns;
eval {
   $reloaded = $ms_ask->get_cxn_from_dsn_table(%args, replicas => $replicas);
};
is(
   $EVAL_ERROR,
   '',
   'Reloading with --ask-pass does not die'
);
is_deeply(
   [ map { "$_" } @$reloaded ],
   [ map { "$_" } @$replicas ],
   'Reloading with --ask-pass reuses the known replica connections'
);
is(
   $made_cxns,
   $cxns_after_first_load,
   'Reloading with --ask-pass does not make new replica connections'
);
is(
   $replicas->[0]->{dbh}->{disconnected} + $replicas->[1]->{dbh}->{disconnected},
   0,
   'Reloading with --ask-pass does not disconnect the known replicas'
);

done_testing;
