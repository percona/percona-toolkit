.. _pt-mongodb-log-explainer:

===================================
:program:`pt-mongodb-log-explainer`
===================================

Filter, aggregate and summarize logs from MongoDB replica sets and sharded clusters
(``mongod`` and ``mongos``).

The tool accepts multiple log files in **text** (legacy) or **JSON** (structured logging, MongoDB 4.4+), classifies lines into events, optionally **correlates** related sequences across nodes, **tags anomalies**, and prints a **chronological timeline** (``timeline``) or a **columnar multi-node view** (``list``).

Usage
=====

.. code-block:: bash

   pt-mongodb-log-explainer [--config FILE] [--since=TIME] [--until=TIME] [-v|-vv] [--no-color]
       [--merge-by-directory] [--skip-merge] [--exclude-regexes=...] [--grep-cmd=PATH]
       [--custom-regexes=...] [--version] [--no-version-check]
       <command> <paths ...>


Commands available
====================

timeline (recommended)
~~~~~~~~~~~~~~~~~~~~~~~~

Merged chronological timeline (one event per line, or JSON).

.. code-block:: bash

   pt-mongodb-log-explainer timeline [flags] <log1> [log2] ...

**Default output format**::

   [timestamp] [node] [host:port] [event_type] [status] [details]

**Examples**

.. code-block:: bash

   pt-mongodb-log-explainer timeline /path/node1.log /path/node2.log
   pt-mongodb-log-explainer timeline --full-scan --elections --replication *.log
   pt-mongodb-log-explainer timeline --errors --highlight-anomalies=true *.log
   pt-mongodb-log-explainer timeline --json *.log
   pt-mongodb-log-explainer timeline --timezone=America/New_York *.log
   pt-mongodb-log-explainer timeline --limit=500 *.log
   pt-mongodb-log-explainer timeline --skip-correlate --skip-anomalies *.log

**Category filters** (OR logic; omit all to include every classified event):

``--elections``
   Election, primary/secondary transitions, heartbeats, topology, quorum.

``--replication``
   Initial sync, rollback, oplog, sync source changes, replication lag.

``--errors``
   Auth, network, socket, DNS, connection pool, write concern, fatals.

``--sharding``
   Chunk migration, balancer, generic sharding lines.

``--performance``
   Slow queries, long-running commands, index builds, timeouts.

**Other timeline flags**

``--full-scan``
   Read entire files (no ``grep -P`` pre-filter).

``--show-repl``
   Show generic ``REPL`` events, which are hidden by default.

``--json``
   JSON array output.

``--highlight-anomalies`` / ``--highlight-anomalies=true``
   Highlight ``[ANOMALY:...]`` tags (respects global ``--no-color``).

``--timezone=ZONE``
   IANA timezone for timestamps (default ``UTC``).

``--limit=N``
   Max events after filters (``0`` = unlimited).

``--skip-correlate`` / ``--skip-anomalies``
   Disable correlation or anomaly passes.


list
~~~~

Columnar output: one column per log / node slice. Pick **one** of ``--all`` **or** any of the grouped flags below.

.. code-block:: bash

   pt-mongodb-log-explainer list { --all | [--states] [--topology] [--events] [--replication] [--cluster] } <paths ...>

**Examples**

.. code-block:: bash

   pt-mongodb-log-explainer list --all node1.log node2.log
   pt-mongodb-log-explainer list --replication --topology --states *.log
   pt-mongodb-log-explainer list --events --topology *.log

``--skip-state-colored-column``
   Do not color idle columns by inferred member state.


summary
~~~~~~~

Show each node with its IP, host:port, replica set, MongoDB version and last known member state.
``(process stopped)`` marks a node whose log ends with a stop.

.. code-block:: bash

   pt-mongodb-log-explainer summary <paths ...>


whois
~~~~~

Resolve a hostname, IPv4, host:port, or member ``_id`` using the translation database built from logs.

.. code-block:: bash

   pt-mongodb-log-explainer whois [--json] [--type { nodename | ip | hostport | _id | auto }] <search> <paths ...>

**Examples**

.. code-block:: bash

   pt-mongodb-log-explainer whois 507f1f77bcf86cd799439011 mongo.log
   pt-mongodb-log-explainer whois 10.0.0.3 *.log
   pt-mongodb-log-explainer whois shard1-primary *.log


ctx
~~~

Dump inferred context (translation DB + per-file contexts) as JSON.

.. code-block:: bash

   pt-mongodb-log-explainer ctx <paths ...>


regex-list
~~~~~~~~~~

Print all built-in regex definitions as JSON (for use with ``--exclude-regexes``).

.. code-block:: bash

   pt-mongodb-log-explainer regex-list


Global flags (before ``<command>``)
===================================

``--config``
   Toolkit configuration file(s). Must be the first argument, written as ``--config FILE``.

``--since`` / ``--until``
   RFC3339 timestamps; only events inside the window are kept.

``--no-color``
   Strip ANSI color sequences from stderr/stdout helpers.

``-v`` / ``-vv``
   Verbose / debug logging. ``-v`` also shows ``REPL`` events in ``timeline`` and identity
   details in ``list``.

``--merge-by-directory`` / ``--skip-merge``
   Control how multi-file logs are merged for identity / columns.

``--exclude-regexes``
   Repeatable; each value removes a regex key (see ``regex-list``).
   Scope: the regex pipeline used by ``list``, ``whois`` and ``ctx``. ``timeline``
   and ``summary`` use the structured parser and reject this flag.

``--grep-cmd``
   ``grep`` or ``ggrep`` (default ``grep``), or its full path in a folder of ``PATH``.
   Anything else is rejected.
   Use ``ggrep`` on macOS when needed. If the chosen grep lacks PCRE ``-P``, the tool
   scans the log files directly.

``--custom-regexes``
   ``PATTERN=message`` pairs separated by ``;`` (optional static message).
   Scope: the regex pipeline used by ``list``, ``whois`` and ``ctx``. Custom
   regexes are not applied to ``timeline`` / ``summary``. When custom regexes
   are set, those commands scan the files directly instead of using ``grep -P``.

``--version`` / ``--no-version-check``
   Print version. Version check is on by default; use ``--no-version-check`` to skip the Percona update API.


Example outputs
===============

.. code-block:: text

   [2026-04-22 10:15:32] [node1] [10.0.0.1:27017] [ELECTION_SUCCESS] [SUCCESS] [term=5]
   [ANOMALY:ELECTION_STORM] [2026-04-22 10:16:01] [node1] [10.0.0.1:27017] [ELECTION_SUCCESS] [SUCCESS] [rs=rs0 term=7]


Event Type Reference
====================

Node / Instance
~~~~~~~~~~~~~~~

==============================  ======================  ======================================================
Event Type                      Category                Description
==============================  ======================  ======================================================
``PROCESS_START``               node                    MongoDB process startup (mongod or mongos)
``PROCESS_SHUTDOWN``            failure                 Graceful or forced shutdown
``NODE_LISTEN``                 node                    Listening for connections on port
==============================  ======================  ======================================================

Replica Set Role & Status
~~~~~~~~~~~~~~~~~~~~~~~~~~~

==============================  ======================  ======================================================
Event Type                      Category                Description
==============================  ======================  ======================================================
``PRIMARY_TRANSITION``          role                    Node became primary
``SECONDARY_TRANSITION``        role                    Node became secondary
``STEPDOWN``                    role                    Primary stepping down (command, no majority, shutdown)
``ELECTION``                    role                    Election event (generic)
``ELECTION_SUCCESS``            role                    Election succeeded
``ELECTION_FAIL``               role                    Election lost, failed or aborted
``MEMBER_STATE``                role                    State change of this node, or of a peer (``peer=``)
``REPL_STATE``                  role                    Replication state info
==============================  ======================  ======================================================

Cluster Topology
~~~~~~~~~~~~~~~~

==============================  ======================  ======================================================
Event Type                      Category                Description
==============================  ======================  ======================================================
``HEARTBEAT``                   topology                Heartbeat success
``HEARTBEAT_FAIL``              topology                Heartbeat failure / timeout
``MEMBER_JOIN``                 topology                New member added to replica set
``MEMBER_LEAVE``                topology                Member removed from replica set
``MEMBER_UNREACHABLE``          topology                Member marked not reachable / DOWN
``RECONFIG``                    topology                Replica set reconfiguration
``RS_CONFIG``                   topology                Replica set config dump
``RS_INITIATE``                 topology                Replica set initiation
``QUORUM_LOSS``                 topology                Node cannot see a majority of the set
``QUORUM_OK``                   topology                Quorum check succeeded
==============================  ======================  ======================================================

Replication Events
~~~~~~~~~~~~~~~~~~

==============================  ======================  ======================================================
Event Type                      Category                Description
==============================  ======================  ======================================================
``INITIAL_SYNC``                replication             Initial sync start / complete / failure
``ROLLBACK``                    replication             Rollback start (WARN), success or failure
``REPL_OPLOG``                  replication             Oplog apply / repl writer activity
``REPL_LAG``                    replication             Replication lag measurement
``SYNC_SOURCE_CHANGE``          replication             Oplog sync source changed
``OPLOG_WINDOW``                replication             Oplog window shrinking warning
``OPLOG_TAIL_SLOW``             replication             Slow oplog tailing
``REPL``                        replication             Generic replication event (REPL component fallback)
==============================  ======================  ======================================================

Failures & Errors
~~~~~~~~~~~~~~~~~

==============================  ======================  ======================================================
Event Type                      Category                Description
==============================  ======================  ======================================================
``NETWORK_ERROR``               failure                 Generic network error / connection closed
``AUTH_FAILURE``                failure                 Authentication failure
``FATAL_ERROR``                 failure                 Fatal assertion or crash
``CONN_POOL_ERROR``             failure                 Connection pool exhaustion
``SOCKET_ERROR``                failure                 Socket exception
``DNS_ERROR``                   failure                 DNS resolution failure
``WRITE_CONCERN_ERROR``         failure                 Write concern timeout or error
==============================  ======================  ======================================================

Sharding Events
~~~~~~~~~~~~~~~~

==============================  ======================  ======================================================
Event Type                      Category                Description
==============================  ======================  ======================================================
``CHUNK_MIGRATION``             sharding                Chunk migration (phase=start/complete/abort)
``BALANCER``                    sharding                Balancer activity (enabled/disabled/round)
``SHARDING``                    sharding                Generic sharding event (component fallback)
==============================  ======================  ======================================================

Performance
~~~~~~~~~~~~~

==============================  ======================  ======================================================
Event Type                      Category                Description
==============================  ======================  ======================================================
``SLOW_QUERY``                  performance             Slow query detected
``SLOW_WRITE``                  performance             Slow write operation
``LONG_RUNNING_CMD``            performance             Command exceeding time threshold
``INDEX_BUILD``                 performance             Index build start / complete (user collections)
``OP_TIMEOUT``                  performance             Operation exceeded MaxTimeMS
``CURSOR_TIMEOUT``              performance             Cursor timed out
==============================  ======================  ======================================================


Anomaly Detection
=================

The tool automatically flags anomalous patterns with ``[ANOMALY:TAG]`` markers.

==============================  ======================================================
Anomaly Tag                     Trigger
==============================  ======================================================
``ROLLBACK``                    Any rollback event
``LAG``                         Replication lag detected
``LAG_SPIKE``                   Numeric lag > 10 seconds
``ELECTION_STORM``              3+ elections within 5 minutes
``FREQUENT_ELECTIONS``          4+ elections within 15 minutes
``TOPOLOGY_FLAP``               5+ member join/leave events in 30 minutes
``NODE_FLAPPING``               3+ restarts of a node in 30 minutes, clean or not
``SYNC_FAILURE``                Initial sync or other sync failure
``SYNC_TIMEOUT``                Initial sync start without completion in 2 hours
``AUTH_BURST``                  5+ auth failures from same node in 1 minute
``SUSTAINED_HB_FAIL``           3+ failures to the same member in 30 seconds
==============================  ======================================================


Event Correlation
=================

The correlator detects cross-node causal sequences and annotates event details
with ``sequence=`` tags. Migrations get only the ``sequence_id``:

- **heartbeat_loss -> election**: Heartbeat failure followed by election within 3 minutes
- **stepdown -> election -> primary**: Stepdown chain with new primary within 30 seconds
- **initial_sync_lifecycle**: Initial sync start matched with its completion/failure
- **restart**: Process shutdown followed by start on the same node within 10 minutes
- **rollback -> recovery**: Rollback followed by oplog catch-up on the same node
- **migration lifecycle**: Chunk migration start matched with complete/abort

Events of different nodes are linked only when the replica set name of both is known.
Rotated logs without a startup line may not contain it.

Related events share a ``sequence_id`` field in JSON output for programmatic grouping.


JSON Output Schema
==================

When using ``timeline --json``, each event is a JSON object::

   {
     "time": "2026-04-20T10:00:06Z",
     "node": "mongo-primary",
     "host_port": "10.0.0.1:27017",
     "event_type": "ELECTION_SUCCESS",
     "status": "SUCCESS",
     "details": "term=1 newState=PRIMARY",
     "category": "role",
     "source_file": "/path/to/node1.log",
     "raw": "<original log line>",
     "anomaly": "ELECTION_STORM",
     "sequence_id": "stepdown-3"
   }

Fields ``raw``, ``anomaly``, and ``sequence_id`` are omitted when empty.


Requirements
============

* ``grep`` or ``ggrep``. PCRE support (``grep -P``) is used when available.
* If ``grep -P`` is not available, the tool scans the log files directly.
* On macOS, install GNU grep (``ggrep``) for the faster pre-filter, or let the tool scan without it.


Compatibility
=============

* MongoDB and Percona Server for MongoDB 4.4 and later: structured JSON logs. Tested with MongoDB 4.4, 5.0, 6.0, 7.0 and 8.0
* MongoDB 4.2: text logs
* Replica sets, sharded clusters (``mongod`` and ``mongos`` logs) and standalone servers

Known issues
============

* In MongoDB 4.2 text logs, the start and the end of a chunk migration are not linked
* A log without a host name is joined with a node when the log contains the line in which the node finds itself in the replica set config (``Found self in config``), or when it is a rotated file of the same log name, the times do not overlap, and the log does not name that node as a peer. A join by file name prints a warning, because logs of different nodes can be copied into one folder. Otherwise ``summary``, ``list`` and ``ctx`` show it separately. When nodes share a host name, ``list`` adds the port, the domain or the replica set to it
* When a log ends or is rotated between a step down request and the state change that follows it, only the state change is shown
* ``whois`` and ``ctx`` copy a piped log, for example ``<(zcat mongod.log.gz)``, to a temporary file, which needs that much free space
* ``list`` and ``whois`` are slower than ``timeline`` on large files. Use ``--since`` and ``--until`` to limit ``list``

Authors
=======

Deepak Rai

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

This program is copyright 2011-2026 Percona LLC and/or its affiliates.

THIS PROGRAM IS PROVIDED "AS IS" AND WITHOUT ANY EXPRESS OR IMPLIED
WARRANTIES, INCLUDING, WITHOUT LIMITATION, THE IMPLIED WARRANTIES OF
MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE.

This program is free software; you can redistribute it and/or modify it under
the terms of the GNU General Public License as published by the Free Software
Foundation, version 2; OR the Perl Artistic License.  On UNIX and similar
systems, you can issue \`man perlgpl' or \`man perlartistic' to read these
licenses.

You should have received a copy of the GNU General Public License along with
this program; if not, write to the Free Software Foundation, Inc., 59 Temple
Place, Suite 330, Boston, MA  02111-1307  USA.

VERSION
=======

:program:`pt-mongodb-log-explainer` 3.7.2

