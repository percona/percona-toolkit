# This program is copyright 2026 Percona LLC and/or its affiliates.
# Feedback and improvements are welcome.
#
# THIS PROGRAM IS PROVIDED "AS IS" AND WITHOUT ANY EXPRESS OR IMPLIED
# WARRANTIES, INCLUDING, WITHOUT LIMITATION, THE IMPLIED WARRANTIES OF
# MERCHANTIBILITY AND FITNESS FOR A PARTICULAR PURPOSE.
#
# This program is free software; you can redistribute it and/or modify it under
# the terms of the GNU General Public License as published by the Free Software
# Foundation, version 2; OR the Perl Artistic License.  On UNIX and similar
# systems, you can issue `man perlgpl' or `man perlartistic' to read these
# licenses.
#
# You should have received a copy of the GNU General Public License, version 2
# along with this program; if not, see <https://www.gnu.org/licenses/>.
# ###########################################################################
# PMMFakeClient package
# ###########################################################################
{
# Package: PMMFakeClient
# PMMFakeClient is a fake PMM client for the test suite, for tests of
# --pmm-push.  It answers like pmm-agent (/local/Status, sent chunked as
# the real one does) and like vmagent (/health, /api/v1/import/prometheus)
# on one port of 127.0.0.1, and keeps every pushed body.  Not used by the
# tools.
#
# Synopsis:
#   my $pmm = PMMFakeClient->new();
#   ... run a tool with --pmm-push --pmm-agent-url $pmm->agent_url ...
#   ok($pmm->wait_for(qr/outcome="ok"/), 'run recorded');
#   $pmm->stop();
package PMMFakeClient;

use strict;
use warnings FATAL => 'all';
use English qw(-no_match_vars);

use IO::Socket::INET;
use File::Temp qw(tempdir);
use POSIX ();
use Time::HiRes ();

# Sub: new
#   Start the fake PMM client in a child process.
#
# Optional Arguments:
#   node_name - Node name that pmm-agent reports (default test-node)
sub new {
   my ( $class, %args ) = @_;
   my $dir    = tempdir(CLEANUP => 1);
   my $listen = IO::Socket::INET->new(
      LocalAddr => '127.0.0.1',
      LocalPort => 0,
      Listen    => 10,
      ReuseAddr => 1,
   ) or die "Cannot listen: $OS_ERROR";
   my $self = bless {
      dir       => $dir,
      push_file => "$dir/pushed.txt",
      port      => $listen->sockport(),
      node_name => $args{node_name} || 'test-node',
      parent    => $PID,
   }, $class;

   my $pid = fork();
   die "Cannot fork: $OS_ERROR" unless defined $pid;
   if ( $pid == 0 ) {
      eval { $self->_serve($listen) };
      POSIX::_exit(0);
   }
   close $listen;
   $self->{pid} = $pid;
   return $self;
}

sub port      { return $_[0]->{port}; }
sub agent_url { return "http://127.0.0.1:$_[0]->{port}"; }
sub push_url  {
   return "http://127.0.0.1:$_[0]->{port}/api/v1/import/prometheus";
}

# Sub: pushed
#   Everything pushed so far, each body followed by a line "--".
sub pushed {
   my ( $self ) = @_;
   return '' unless -f $self->{push_file};
   open my $fh, '<', $self->{push_file} or die $OS_ERROR;
   local $INPUT_RECORD_SEPARATOR = undef;
   my $s = <$fh>;
   close $fh;
   return $s;
}

# Sub: last_push
#   The last body pushed.
sub last_push {
   my ( $self ) = @_;
   my @bodies = split(/^--\n/m, $self->pushed());
   return @bodies ? $bodies[-1] : '';
}

# Sub: reset
#   Forget what was pushed.
sub reset {
   my ( $self ) = @_;
   unlink $self->{push_file};
   return;
}

# Sub: wait_for
#   Wait until something pushed matches a pattern.
#
# Parameters:
#   $re   - Pattern
#   $secs - Seconds to wait (default 5)
#
# Returns:
#   True if it matched in time
sub wait_for {
   my ( $self, $re, $secs ) = @_;
   my $deadline = Time::HiRes::time() + ($secs || 5);
   while ( Time::HiRes::time() < $deadline ) {
      return 1 if $self->pushed() =~ $re;
      Time::HiRes::sleep(0.1);
   }
   return 0;
}

# Sub: stop
#   Stop the fake PMM client.
sub stop {
   my ( $self ) = @_;
   my $pid = delete $self->{pid} or return;
   kill 'TERM', $pid;
   waitpid($pid, 0);
   return;
}

sub DESTROY {
   my ( $self ) = @_;
   $self->stop() if $PID == $self->{parent};
   return;
}

# Sub: status_json
#   The body of pmm-agent's /local/Status that the fake client sends.
sub status_json {
   my ( $self ) = @_;
   return '{"agent_id":"a1","runs_on_node_id":"n1",'
      . '"node_name":"' . $self->{node_name} . '","agents_info":['
      . '{"agent_id":"x","agent_type":"AGENT_TYPE_NODE_EXPORTER",'
      .   '"status":"AGENT_STATUS_RUNNING","listen_port":1},'
      . '{"agent_id":"y","agent_type":"AGENT_TYPE_VM_AGENT",'
      .   '"status":"AGENT_STATUS_RUNNING","listen_port":' . $self->{port}
      . '}],"server_info":{"version":"3.11.0"}}';
}

sub _serve {
   my ( $self, $listen ) = @_;
   my $status = $self->status_json();
   while ( my $c = $listen->accept() ) {
      my $req = '';
      while ( my $l = <$c> ) {
         $req .= $l;
         last if $l eq "\r\n";
      }
      my ($method, $path) = $req =~ m/^(\S+) (\S+)/;
      $path = '' unless defined $path;
      my ($len) = $req =~ m/content-length: (\d+)/i;
      my $body = '';
      read($c, $body, $len) if $len;
      if ( $path eq '/local/Status' ) {
         my $half = int(length($status) / 2);
         printf $c "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n"
            . "Connection: close\r\n\r\n%x\r\n%s\r\n%x\r\n%s\r\n0\r\n\r\n",
            $half, substr($status, 0, $half),
            length($status) - $half, substr($status, $half);
      }
      else {
         my ($code, $out) = (404, 'not found');
         if ( $path eq '/health' ) {
            ($code, $out) = (200, 'OK');
         }
         elsif ( $method eq 'POST' && $path eq '/api/v1/import/prometheus' ) {
            open my $fh, '>>', $self->{push_file} or die $OS_ERROR;
            print $fh $body, "--\n";
            close $fh;
            ($code, $out) = (204, '');
         }
         print $c "HTTP/1.1 $code X\r\nContent-Length: " . length($out)
            . "\r\nConnection: close\r\n\r\n$out";
      }
      close $c;
   }
   return;
}

1;
}
# ###########################################################################
# End PMMFakeClient package
# ###########################################################################
