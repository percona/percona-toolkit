.. _pt-unused-indexes:

============================
:program:`pt-unused-indexes`
============================

Find indexes that no query has used on **any** server of a MySQL topology, and
print the statements that make them invisible (or drop them).

Index usage from one server is not enough. An index can be idle on the primary
and still serve the reports that run on a replica or an Aurora reader.
``pt-unused-indexes`` starts at the primary and finds the rest of the topology:

* replicas, their replicas, and circular replication
* Galera / Percona XtraDB Cluster peers
* Aurora MySQL instances

It reads ``sys.schema_unused_indexes`` on every server and keeps only the
indexes that are unused everywhere. It only reads; it never runs the statements
it prints.

.. important::

   The result is reliable only if, on **every** server, ``performance_schema``
   is ``ON``, the instrument ``wait/io/table/sql/handler`` and the consumer
   ``global_instrumentation`` are enabled, and they have been enabled **long
   enough** to see the whole workload: a full business cycle, including weekly
   or monthly jobs.

   Index usage is counted only from the time Performance Schema and these
   instruments were enabled, or from the last restart. Many servers run with
   Performance Schema off, or enable instruments online: an index used by a
   job that has not run since then looks unused. ``pt-unused-indexes`` checks
   that they are enabled now (see `Safety checks`_), but it cannot tell since
   when.

Usage
=====

.. code-block:: bash

   pt-unused-indexes [OPTIONS] PRIMARY

``PRIMARY`` is a DSN (``h=host,P=3306,u=user``; keys ``h``, ``P``, ``u``,
``p``, ``S``, ``F``, ``A``), ``alias=host:port``, ``host:port``, or an alias
from :option:`--inventory`.

Examples
--------

The primary as a DSN; replicas, cluster peers and Aurora instances are found
from it:

.. code-block:: bash

   pt-unused-indexes h=10.0.0.10,u=percona --ask-pass

Only some databases or tables, and ``DROP`` statements instead of
``INVISIBLE``:

.. code-block:: bash

   pt-unused-indexes h=10.0.0.10 --databases app,orders --tables users,orders --action drop

Machine-readable output:

.. code-block:: bash

   pt-unused-indexes h=10.0.0.10 --format json > unused.json

Credentials come from ``~/.my.cnf`` (``[client]`` section) when it exists, from
:option:`--defaults-file`, from the DSN, or from :option:`--user`,
:option:`--password` and :option:`--ask-pass`. Replicas and peers use the
primary's user and password.

With an inventory
-----------------

An inventory names the servers. It is needed only for servers that cannot be
found automatically (see `How the topology is found`_). Each line is
``alias=host:port``, ``host:port`` or a DSN:

.. code-block:: ini

   # inventory.txt
   db-primary=10.0.0.10:3306
   db-replica-1=10.0.0.11:3306
   db-replica-2=10.0.0.12:3307
   h=10.0.0.13,P=3306,u=other_user

.. code-block:: bash

   pt-unused-indexes --inventory inventory.txt db-primary
   pt-unused-indexes db-primary=10.0.0.10:3306 --replicas "repl1=10.0.0.11:3306,10.0.0.12:3307"

Inventory nodes that are not in the primary's topology are left out, so one
inventory can list several topologies.

Aurora MySQL
------------

Give the cluster (writer) endpoint. ``pt-unused-indexes`` reads
``information_schema.replica_host_status`` and connects to each instance
endpoint (``<instance-id>.<cluster-suffix>``):

.. code-block:: bash

   pt-unused-indexes h=prod.cluster-abc123.us-east-1.rds.amazonaws.com,u=admin --ask-pass

In an inventory, aliases that start with the writer's alias (``aurora``,
``aurora-reader-1``, ...) belong to the same cluster.

Sample output
=============

.. code-block:: none

   === Step 1: Discovering topology ===
   Mapping the topology from the primary 10.0.0.10:3306...

   Resolved topology (3 servers):
     10.0.0.10:3306                           primary
     10.0.0.11:3306                           replica of 10.0.0.10:3306 (SHOW REPLICAS)
     10.0.0.12:3307                           replica of 10.0.0.10:3306 (SHOW REPLICAS)

   === Step 2: Checking unused indexes on each server ===
   Checking [PRIMARY] 10.0.0.10:3306 - 8.0.36-28 - uptime 42.1 days
     └─ Found 12 unused index candidates on this server.
   Checking [REPLICA/PEER] 10.0.0.11:3306 - 8.0.36-28 - uptime 42.1 days
     └─ Found 8 unused index candidates on this server.
   Checking [REPLICA/PEER] 10.0.0.12:3307 - 8.0.36-28 - uptime 14.0 days
     └─ Found 5 unused index candidates on this server.

   === Step 3: Intersecting unused indexes across the topology ===

   Unused on ALL 3 checked servers:
   ====================================================================================================
   SCHEMA               | TABLE                        | INDEX NAME               | COLUMNS
   ----------------------------------------------------------------------------------------------------
   app_db               | orders                       | idx_legacy_status        | `status`, `created_at`
   app_db               | users                        | idx_created_at           | `created_at`
   ====================================================================================================

   Total candidate indexes: 2

   Generated DDL statements (run on the primary 10.0.0.10:3306):
   ----------------------------------------------------------------------------------------------------
   ALTER TABLE `app_db`.`orders` ALTER INDEX `idx_legacy_status` INVISIBLE;
   ALTER TABLE `app_db`.`users` ALTER INDEX `idx_created_at` INVISIBLE;

   -- To undo:
   -- ALTER TABLE `app_db`.`orders` ALTER INDEX `idx_legacy_status` VISIBLE;
   -- ALTER TABLE `app_db`.`users` ALTER INDEX `idx_created_at` VISIBLE;
   ----------------------------------------------------------------------------------------------------

How the topology is found
=========================

From the primary, and then from every server found:

.. list-table::
   :header-rows: 1
   :widths: 35 65

   * - Source
     - What it finds
   * - ``SHOW PROCESSLIST`` (Binlog Dump threads)
     - Replicas connected now. The processlist shows their host but not their
       port, so the source's port is tried, and the server counts only if it
       really replicates from that source.
   * - ``SHOW REPLICAS`` / ``SHOW SLAVE HOSTS``
     - Replicas that set ``report_host`` (and ``report_port``), with the right
       port.
   * - ``wsrep_incoming_addresses``
     - Galera / Percona XtraDB Cluster peers.
   * - ``information_schema.replica_host_status``
     - Aurora instances.
   * - :option:`--inventory`, :option:`--replicas`
     - Nodes that replicate from a server found (``SHOW REPLICA STATUS``), or
       share its Galera cluster or Aurora cluster.
   * - ``--recursion-method dsn=D=db,t=tbl``
     - Every server in a DSN table, as in :program:`pt-table-checksum`.

A server reached through two addresses is checked once.

**Missing replicas stop the check.** ``pt-unused-indexes`` counts the Binlog
Dump threads on every server and compares that number with the replicas it
found. If a replica was not found, it stops and asks you to add the replica to
:option:`--inventory` (or set ``report_host`` and ``report_port`` on it). This
happens, for example, with a replica on another port than its source, or on the
same host. A binlog reader (Debezium, ``mysqlbinlog``) also has a Binlog Dump
thread. If that is the cause, use ``--recursion-method hosts`` or
:option:`--force`.

Safety checks
=============

An index is reported only if every one of these holds:

* It is unused on **every** server of the topology. If a server of the
  topology cannot be checked, the tool stops; :option:`--force` uses the
  servers it could check (unsafe). Unreachable inventory nodes only cause a
  warning, because they may belong to another topology.
* No replica is missing (see `How the topology is found`_).
* Index usage is really recorded on every server: ``performance_schema`` is
  ``ON``, the instrument ``wait/io/table/sql/handler`` and the consumer
  ``global_instrumentation`` are enabled, and ``setup_objects`` does not turn
  tables off. Without these, every index looks unused.
* It is not a primary key or a unique key (``sys.schema_unused_indexes``
  leaves them out).
* It does not back a foreign key, on either side: the leading column is not a
  foreign key column of its table, and not a column that another table's
  foreign key references.

It also warns about servers that have been up for less than
:option:`--min-uptime` days (default 7). Usage statistics start again at every
restart, so a weekly or monthly job may not have run yet.

Statements
==========

:option:`--action` picks the statements: ``invisible`` (default), ``drop``, or
``both``. Each one comes with its undo statement.

.. list-table::
   :header-rows: 1

   * - Server
     - ``invisible``
     - Undo
   * - MySQL 8.0 and later
     - ``ALTER TABLE t ALTER INDEX i INVISIBLE``
     - ``... VISIBLE``
   * - MariaDB 10.6 and later
     - ``ALTER TABLE t ALTER INDEX i IGNORED``
     - ``... NOT IGNORED``
   * - MySQL 5.7, MariaDB before 10.6
     - Not available: use ``--action drop``
     -

The undo of ``drop`` re-creates the index from its definition on the primary
(prefix lengths, ``DESC``, functional key parts, ``FULLTEXT``, ``SPATIAL``). An
index that is already invisible is reported (an invisible index is never used)
but gets no ``INVISIBLE`` statement.

Make indexes invisible first. Watch the workload for a full business cycle,
then drop them.

Options
=======

Run ``pt-unused-indexes --help`` for the full list.

Topology
--------

.. option:: --inventory FILE

   Nodes to consider: ``alias=host:port``, ``host:port`` or a DSN per line.

.. option:: --replicas LIST

   More nodes, comma-separated: ``alias=host:port,host:port``.

.. option:: --recursion-method LIST

   default: ``processlist,hosts``

   How to find replicas: ``processlist``, ``hosts``, ``dsn=DSN``, ``none``.

.. option:: --force

   Continue when a server cannot be checked or a replica is missing (unsafe).

.. option:: --min-uptime DAYS

   default: 7

   Warn about servers up for less than ``DAYS`` days. ``0`` disables the
   warning.

Filters
-------

.. option:: -d, --databases LIST

   Check only these databases.

.. option:: --ignore-databases LIST

   Skip these databases.

.. option:: -t, --tables LIST

   Check only these tables (``table`` or ``db.table``).

.. option:: --ignore-tables LIST

   Skip these tables (``table`` or ``db.table``).

Output
------

.. option:: --action ACTION

   default: ``invisible``

   Statements to print: ``invisible``, ``drop`` or ``both``.

.. option:: --format FORMAT

   default: ``text``

   Output format: ``text`` or ``json``.

.. option:: --no-summary

   Print only the statements.

.. option:: --color WHEN

   default: ``auto``

   Use colors: ``auto``, ``always`` or ``never``.

Connection
----------

.. option:: -h, --host HOST

   Connect to this host.

.. option:: -P, --port PORT

   Port number to use for the connection.

.. option:: -u, --user USER

   User for login if not the current user.

.. option:: -p, --password PASSWORD

   Password to use when connecting.

.. option:: --ask-pass

   Prompt for a password when connecting.

.. option:: -S, --socket FILE

   Socket file to use for the connection.

.. option:: -A, --charset CHARSET

   Default character set.

.. option:: -F, --defaults-file FILE

   Read user, password, host, port and socket from the ``[client]`` section
   of this file. Default: ``~/.my.cnf`` when it exists.

.. option:: --ssl-mode MODE

   default: ``preferred``

   ``disabled``, ``preferred``, ``required`` or ``verify_identity``.

.. option:: --connect-timeout SECS

   default: 5

   Connection timeout, in seconds.

General
-------

.. option:: --config FILE[,FILE]

   Read this comma-separated list of configuration files instead of the
   defaults. If given, this must be the first option on the command line,
   without ``=`` (``--config FILE``). ``--config ''`` reads no file.

.. option:: --[no]version-check

   default: yes

   Check for a newer version of the tool at startup, as the other Percona
   Toolkit tools do.

.. option:: --version

   Show the version and exit.

.. option:: --help

   Show help and exit.

Exit status
-----------

``0``: the check ran, whether or not it found unused indexes.

``1``: an error, or a server of the topology could not be checked or a replica
is missing (without :option:`--force`).

Configuration files
===================

As in the other Percona Toolkit tools, options are read from these files, in
this order, before the command line:

.. code-block:: none

   /etc/percona-toolkit/percona-toolkit.conf
   /etc/percona-toolkit/pt-unused-indexes.conf
   ~/.percona-toolkit.conf
   ~/.pt-unused-indexes.conf

One option per line, without the dashes:

.. code-block:: ini

   user=percona
   action=drop
   force
   no-version-check

A line ``--`` ends the options: the lines after it are arguments, such as the
``PRIMARY`` server. The options are parsed with the toolkit's common code
(``kong`` and ``lib/config``), as in the other Go tools.

Privileges
==========

On every server:

* ``SELECT`` on ``sys``, ``performance_schema`` and the tables checked (for
  ``information_schema``)
* ``PROCESS`` (other users' threads in the processlist)
* ``REPLICATION CLIENT`` and ``REPLICATION SLAVE`` (``SHOW REPLICA STATUS``,
  ``SHOW REPLICAS``)

Authors
=======

Arunjith Aravindan

ABOUT PERCONA TOOLKIT
=====================

This tool is part of Percona Toolkit, a collection of advanced command-line
tools for MySQL developed by Percona.  Percona Toolkit was forked from two
projects in June, 2011: Maatkit and Aspersa.  Those projects were created by
Baron Schwartz and primarily developed by him and Daniel Nichter.  Visit
`http://www.percona.com/software/ <http://www.percona.com/software/>`_ to learn about other free, open-source
software from Percona.

COPYRIGHT, LICENSE, AND WARRANTY
================================

This program is copyright 2026 Percona LLC and/or its affiliates.

THIS PROGRAM IS PROVIDED "AS IS" AND WITHOUT ANY EXPRESS OR IMPLIED
WARRANTIES, INCLUDING, WITHOUT LIMITATION, THE IMPLIED WARRANTIES OF
MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE.

This program is free software; you can redistribute it and/or modify it under
the terms of the GNU General Public License as published by the Free Software
Foundation, version 2.

You should have received a copy of the GNU General Public License, version 2
along with this program; if not, see <https://www.gnu.org/licenses/>.

VERSION
=======

:program:`pt-unused-indexes` 3.7.2
