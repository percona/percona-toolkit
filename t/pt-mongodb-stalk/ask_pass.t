#!/usr/bin/env perl

# --ask-pass: the password is read as typed, and the tool needs a terminal.
# Uses the fake commands; no MongoDB server.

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

my @args = (
   "--host", "localhost", "--port", "27017", "--user", "admin", "--ask-pass",
   "--no-stalk", "--run-time", "1", "--sleep-collect", "1",
   "--iterations", "1", "--sleep", "0",
   "--disk-pct-free", "1", "--disk-bytes-free", "1",
);

# Standard input is not a terminal: a clear error instead of stty errors.
my $pid = open my $fh, "-|";
die "Cannot fork: $OS_ERROR" unless defined $pid;
if ( !$pid ) {
   open STDIN, "<", "/dev/null" or die "Cannot open /dev/null: $OS_ERROR";
   open STDERR, ">&", \*STDOUT or die "Cannot redirect stderr: $OS_ERROR";
   exec "bash", $tool, @args, "--dest", "$tmpdir/no-tty", "--pid", "$tmpdir/no-tty.pid";
   die "Cannot exec: $OS_ERROR";
}
my $output = do { local $INPUT_RECORD_SEPARATOR; <$fh> };
close $fh;
is($CHILD_ERROR >> 8, 1, "--ask-pass without a terminal exits 1");
like($output, qr/--ask-pass needs a terminal/, "--ask-pass without a terminal says so");
unlike($output, qr/stty:/, "--ask-pass without a terminal gives no stty error");

# On a terminal, the password is read as typed: backslashes and spaces kept.
SKIP: {
   eval { require IO::Pty; 1 } or skip "IO::Pty is not installed", 2;
   my $typed = ' pa\ss\\word ';
   unlink $ENV{MONGOSH_LOG};

   my $pty = IO::Pty->new;
   my $child = fork();
   die "Cannot fork: $OS_ERROR" unless defined $child;
   if ( !$child ) {
      $pty->make_slave_controlling_terminal;
      my $slave = $pty->slave;
      open STDIN,  "<&", $slave or die "Cannot dup stdin: $OS_ERROR";
      open STDOUT, ">&", $slave or die "Cannot dup stdout: $OS_ERROR";
      open STDERR, ">&", $slave or die "Cannot dup stderr: $OS_ERROR";
      close $pty;
      exec "bash", $tool, @args, "--dest", "$tmpdir/tty", "--pid", "$tmpdir/tty.pid";
      die "Cannot exec: $OS_ERROR";
   }
   $pty->close_slave;
   my $seen = '';
   my $waited = 0;
   while ( $seen !~ /Enter MongoDB password: / && $waited++ < 300 ) {
      my $rin = '';
      vec($rin, fileno($pty), 1) = 1;
      if ( select($rin, undef, undef, 0.1) ) {
         sysread($pty, $seen, 4096, length $seen) or last;
      }
   }
   print {$pty} "$typed\n";
   # Read until the tool exits, so it never blocks on a full terminal.
   while ( 1 ) {
      my $rin = '';
      vec($rin, fileno($pty), 1) = 1;
      last if waitpid($child, 1) > 0;   # 1 = WNOHANG
      if ( select($rin, undef, undef, 0.1) ) {
         sysread($pty, my $buf, 4096) or last;
      }
   }
   waitpid($child, 0);

   (my $encoded = $typed) =~ s/([^A-Za-z0-9\-._~])/sprintf("%%%02X", ord $1)/ge;
   my $log = -f $ENV{MONGOSH_LOG} ? slurp_file($ENV{MONGOSH_LOG}) : '';
   like($log, qr{mongodb://admin:\Q$encoded\E\@localhost:27017/},
      "--ask-pass keeps backslashes and spaces in the password");
   unlike($log, qr{mongodb://admin:pass?word\@}, "--ask-pass does not drop backslashes");
}

done_testing;
