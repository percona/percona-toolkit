# PostgreSQL sandbox

The PostgreSQL test environment for the Percona Toolkit Go tools.

`test-env start` starts a primary and a streaming standby and loads two
databases, `pagila` (the PostgreSQL port of Sakila) and `pt_test`. The servers
are native processes under `/tmp/pt-pg-sandbox`: no Docker, no root.

## Prerequisites

- PostgreSQL 14 or newer, server and client binaries. Tested with 14 to 18.
- The `openssl` command, to make the SSL certificates.
- Go, to build and run the tests. If your distribution ships an older Go than
  `go.mod` asks for, set `GOTOOLCHAIN=auto`.

`PT_PG_SANDBOX_BASEDIR` selects the PostgreSQL to test: it is the directory
that has `bin/postgres`, and the version is taken from there.

| Installation | `PT_PG_SANDBOX_BASEDIR` |
|---|---|
| Debian, Ubuntu: `postgresql-18` from [PGDG][pgdg] | `/usr/lib/postgresql/18` |
| RHEL, Oracle Linux: `postgresql18-server` from [PGDG][pgdg] | `/usr/pgsql-18` |
| Fedora: `postgresql-server` | `/usr` |
| macOS: `postgresql@18` from Homebrew | `$(brew --prefix postgresql@18)` |
| Tarball or own build | its top directory |

[pgdg]: https://www.postgresql.org/download/

## Usage

```sh
export PT_PG_SANDBOX_BASEDIR=/usr/lib/postgresql/18
sandbox-pg/test-env checkconfig   # verify the prerequisites
make -C src/go test-pg            # build, start the sandbox, run the tests, stop it
```

`test-pg` is a target of the Makefile in `src/go`. The Makefile that
`perl Makefile.PL` generates in the top directory does not have it.

`make test-pg` uses a sandbox that is already running and leaves it running.
`sandbox-pg/test-env test` does the same without building `bin/pt-pg-summary`.

To keep the sandbox between runs:

```sh
sandbox-pg/test-env start
sandbox-pg/test-env status
cd src/go && go test -v ./pt-pg-summary/... ./lib/pginfo/...
cd ../.. && sandbox-pg/test-env stop
```

`test-env kill` removes the sandbox if `stop` cannot finish.

The tests skip when no sandbox is running. Set `PT_PG_SANDBOX_REQUIRED=1` to
make them fail instead; `make test-pg` and `test-env test` always do.

## Connecting

`start` writes the settings to `/tmp/pt-pg-sandbox/env`, the Go tests read them
from there:

```sh
. /tmp/pt-pg-sandbox/env
PGPASSWORD=$PG_PASSWORD psql -h $PG_IPV4_HOST -p $PG_SOURCE_PORT -U $PG_USERNAME pagila
psql -h "$PG_SOCKET_DIR" -p $PG_REPLICA_PORT -U $PG_USERNAME pagila
```

TCP connections need the password, connections over the Unix socket do not.
Both servers accept SSL. `PG_SSL_DIR` has the CA (`ca.crt`) and a client
certificate for `PG_USERNAME` (`client.crt`, `client.key`). It is not set if
PostgreSQL is built without SSL.

| Variable | Default | |
|---|---|---|
| `TMP_DIR` | `/tmp` | parent directory of `pt-pg-sandbox` |
| `PG_SOURCE_PORT` | `65432` | port of the primary |
| `PG_REPLICA_PORT` | `65433` | port of the standby |
| `PT_PG_SANDBOX_ENV` | `/tmp/pt-pg-sandbox/env` | path of the settings file |

## Test data

`init.sql` creates the databases and loads `data/pagila/`. `load` and `clean`
work without the sandbox too, on any server given by a connection string:

```sh
sandbox-pg/test-env load "host=db.example.com user=postgres dbname=postgres"
sandbox-pg/test-env clean "host=db.example.com user=postgres dbname=postgres"
```

The user needs the right to create databases, the server does not need a
`postgres` role. `clean` drops the `pagila` and `pt_test` databases on that
server and needs PostgreSQL 13 or newer there. If `load` fails, run `clean`
before the next `load`.
