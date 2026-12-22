#!/usr/bin/env perl

BEGIN {
   die "The PERCONA_TOOLKIT_BRANCH environment variable is not set.\n"
      unless $ENV{PERCONA_TOOLKIT_BRANCH} && -d $ENV{PERCONA_TOOLKIT_BRANCH};
   unshift @INC, "$ENV{PERCONA_TOOLKIT_BRANCH}/lib";
};

use strict;
use warnings FATAL => 'all';
use Test::More tests => 5;

use PerconaTest;

# Minimized slow-log excerpts. The space after the empty Rows_examined:
# is significant: the parser sees an empty value, not a missing attribute.
my $sample = "$trunk/t/pt-query-digest/samples/pt-2519.log";
my $digest = "$trunk/bin/pt-query-digest";
# Perl reads the hash seed at startup, so run the digest in a fresh interpreter.
local $ENV{PERL_HASH_SEED} = '00';
local $ENV{PERL_PERTURB_KEYS} = '0';
my $report = `"$^X" "$digest" --report-format=header,query_report --limit=100% "$sample" 2>&1`;
my $status = $?;

is(
   $status,
   0,
   'Digest completes'
);

unlike(
   $report,
   qr/Pipeline process|Will retry/,
   'No pipeline errors or retries'
);

like(
   $report,
   qr/^# Overall: 3 total, 3 unique,/m,
   'Counts three queries, skipping the truncated SET timestamp'
);

like(
   $report,
   qr/^SELECT t2\.\* FROM t2 INNER JOIN t3\b/m,
   'Aggregates the query with empty Rows_examined'
);

like(
   $report,
   qr/^SELECT id FROM t5\b/m,
   'Reports the valid query after the skipped event'
);
