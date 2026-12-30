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
# PMMRunReporter package
# ###########################################################################
{
# Package: PMMRunReporter
# PMMRunReporter is a PMMReporter that also sends what pt-pmm-run measures of
# the command it runs: CPU time, memory and I/O.  It adds a message "res"
# (name=value pairs) to PMMReporter's messages and adds its values to the
# heartbeat and to the run record.
package PMMRunReporter;
use base 'PMMReporter';

use strict;
use warnings FATAL => 'all';
use English qw(-no_match_vars);
use constant PTDEBUG => $ENV{PTDEBUG} || 0;

# Metric (after pt_run_ or pt_run_live_) and label of each value.
my %metric = (
   cpu_user   => [ 'cpu_seconds',   [ mode      => 'user'   ] ],
   cpu_system => [ 'cpu_seconds',   [ mode      => 'system' ] ],
   rss        => [ 'rss_bytes'                                ],
   max_rss    => [ 'max_rss_bytes'                            ],
   io_read    => [ 'io_bytes',      [ direction => 'read'   ] ],
   io_write   => [ 'io_bytes',      [ direction => 'write'  ] ],
);
my @live_values  = qw(cpu_user cpu_system rss io_read io_write);
my @final_values = qw(cpu_user cpu_system max_rss io_read io_write);

# Sub: resources
#   Record the latest values of the command: cpu_user, cpu_system (seconds),
#   rss, max_rss, io_read, io_write (bytes).  They are sent with the next
#   heartbeat, and the last ones with the run record.
sub resources {
   my ( $self, %values ) = @_;
   return unless $self->_owner() && !$self->{finished};
   eval {
      my @pairs = map  { "$_=$values{$_}" }
                  grep { $metric{$_} && defined $values{$_}
                         && $values{$_} =~ m/^\d+(?:\.\d+)?$/ }
                  sort keys %values;
      $self->_event('res', @pairs) if @pairs;
   };
   PTDEBUG && $EVAL_ERROR && PMMReporter::_d($EVAL_ERROR);
   return;
}

sub _apply_line {
   my ( $self, $line ) = @_;
   my (undef, $verb, @args) = split(/\t/, $line, -1);
   if ( $verb && $verb eq 'res' ) {
      foreach my $pair ( @args ) {
         my ($name, $value) = split(/=/, $pair, 2);
         $self->{state}->{res}->{$name} = $value
            if $name && $metric{$name} && defined $value;
      }
      return 0;  # sent with the next heartbeat
   }
   return $self->SUPER::_apply_line($line);
}

sub live_payload {
   my ( $self ) = @_;
   my $out = $self->SUPER::live_payload();
   $out .= _samples('pt_run_live_', $self->labels(), [],
      $self->{state}->{res}, @live_values);
   return $out;
}

sub final_payload {
   my ( $self ) = @_;
   my $s   = $self->{state};
   my $out = $self->SUPER::final_payload();
   $out .= _samples('pt_run_', $self->labels(),
      [[ outcome => $s->{outcome} || 'unknown' ]], $s->{res}, @final_values);
   return $out;
}

# Sub: preview
#   What this run would send to PMM, for --dry-run.  Looks for the PMM client
#   (two GET requests) but sends nothing.
#
# Returns:
#   (found, message, live, final): whether the PMM client was found, why not,
#   the metrics sent while the command runs, and the run record of a command
#   that ends at once with exit status 0
sub preview {
   my ( $self ) = @_;
   my ($found, $msg) = $self->detect();
   $self->{node_name} ||= Sys::Hostname::hostname();
   $self->_apply_line(PMMReporter::_line('stage', 'running'));
   my $live = $self->live_payload();
   $self->_apply_line(PMMReporter::_line('end',
      $self->{dry_run} ? 'dry-run' : 'ok', 0));
   return ($found, $msg, $live, $self->final_payload());
}

sub _samples {
   my ( $prefix, $labels, $extra, $values, @names ) = @_;
   return '' unless $values;
   my $out = '';
   foreach my $name ( @names ) {
      next unless defined $values->{$name};
      my ($metric, $label) = @{$metric{$name}};
      $out .= PMMReporter::format_sample($prefix . $metric, $labels,
         [ @$extra, ($label ? $label : ()) ], $values->{$name});
   }
   return $out;
}

1;
}
# ###########################################################################
# End PMMRunReporter package
# ###########################################################################
