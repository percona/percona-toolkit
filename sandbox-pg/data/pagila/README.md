# Pagila

Vendored copy of the [Pagila](https://github.com/devrimgunduz/pagila) sample
database, the PostgreSQL port of the Sakila database that `sandbox/sakila-db`
provides for MySQL. Pagila is made available under the PostgreSQL license.

    Upstream: https://github.com/devrimgunduz/pagila
    Tag:      pagila-v3.1.0

The files are upstream dumps with one change: the `ALTER ... OWNER TO postgres`
statements are removed, so they load on servers without a `postgres` role. This
tag is used because later
releases require the `vector` extension, which the sandbox does not install:
the sandbox runs a stock PostgreSQL with no extra extensions.

`sandbox-pg/init.sql` loads them, see `test-env load`.
