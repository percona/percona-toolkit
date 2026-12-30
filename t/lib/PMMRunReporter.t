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

use HTTP::Micro;
use PMMReporter;
use PMMRunReporter;
use PMMFakeClient;

my $pmm = PMMFakeClient->new();

sub reporter {
   return PMMRunReporter->new(
      tool      => 'mysqldump',
      agent_url => $pmm->agent_url(),
      fork      => 0,
      @_,
   );
}

# start() and finish() print messages.
sub quietly {
   my ( $code ) = @_;
   open my $fh, '>', \my $out or die $OS_ERROR;
   my $old = select $fh;
   $code->();
   select $old;
   return;
}

# ###########################################################################
# resources(): sent with the heartbeat and with the run record.
# ###########################################################################
my $r = reporter();
quietly(sub { $r->start() });
$r->resources(
   cpu_user   => '1.50',
   cpu_system => '0.25',
   rss        => 1000,
   max_rss    => 2000,
   io_read    => 512,
   io_write   => 'bad',
   other      => 1,
);
my $live = $r->live_payload();
like(
   $live,
   qr/^pt_run_live_cpu_seconds\{[^}]*mode="user"\} 1\.500$/m,
   'live: CPU time'
);
like($live, qr/^pt_run_live_rss_bytes\{[^}]*\} 1000$/m, 'live: memory');
unlike($live, qr/max_rss/, 'live: most memory is not sent');
unlike($live, qr/direction="write"|other/, 'bad and unknown values ignored');

quietly(sub { $r->finish(exit_status => 0) });
like(
   $pmm->pushed(),
   qr/^pt_run_max_rss_bytes\{[^}]*outcome="ok"\} 2000$/m,
   'run record: most memory'
);
like(
   $pmm->pushed(),
   qr/^pt_run_io_bytes\{[^}]*outcome="ok",direction="read"\} 512$/m,
   'run record: I\/O'
);

# ###########################################################################
# preview(): what would be sent, without sending it.
# ###########################################################################
$pmm->reset();
my ($found, $msg, $final);
($found, $msg, $live, $final) = reporter()->preview();
ok($found, 'preview: PMM client found');
like(
   $live,
   qr/^pt_run_active\{[^}]*node_name="test-node"[^}]*stage="running"\} 1$/m,
   'preview: heartbeat'
);
like($final, qr/^pt_run_info\{[^}]*outcome="ok"/m, 'preview: run record');
is($pmm->pushed(), '', 'preview: nothing sent');

($found, $msg, $live, $final)
   = reporter(agent_url => 'http://127.0.0.1:9', dry_run => 1)->preview();
ok(!$found, 'preview: no PMM client');
like($msg, qr/no PMM client found/, 'preview: no PMM client: says so');
like($final, qr/outcome="dry-run"/, 'preview: a dry run of the command');

$pmm->stop();
done_testing;
