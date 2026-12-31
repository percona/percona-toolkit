.. pt-pg-summary:

========================
:program:`pt-pg-summary`
========================

``pt-pg-summary`` collects information about a PostgreSQL cluster.

Synopsis
========

.. code-block:: bash

   pt-pg-summary [OPTIONS]

Description
===========

``pt-pg-summary`` connects to a PostgreSQL server and prints a report about
the instance, the databases, replication, WAL, security, vacuum state and
configuration.

Supported PostgreSQL versions are 14 to 18.

The tool runs on the database host to see the host-side details (local
instances, executable path, pidfile, configuration files, Transparent Huge
Pages). Run it as the ``postgres`` operating system user or as ``root``. When
it runs on another host, in a separate container, or as another user, the
sections that need the host are shortened or say that they are not readable,
and the rest of the report is still printed.

Privileges
----------

The tool works with any role. A superuser gives the complete report. A role
that is a member of ``pg_monitor`` gives most of it::

  GRANT pg_monitor TO report_user;

``pg_monitor`` includes ``pg_read_all_settings`` and ``pg_read_all_stats``.

Without the privileges the report is still printed, and each line that cannot
be filled says ``(not readable: needs ...)``:

* ``needs pg_monitor or superuser``: the WAL directory (``pg_ls_waldir()``),
  details of other users' sessions (``pg_stat_activity``) and settings that
  are hidden from the role, such as ``config_file``.
* ``needs CONNECT, pg_monitor or superuser``: the size of a database.
* ``needs superuser``: the ``pg_hba.conf`` rules (``pg_hba_file_rules``) and
  the kinds of passwords (``pg_authid``). ``pg_monitor`` does not give them.
* ``needs superuser, or EXECUTE on pg_read_file, pg_stat_file and pg_ls_dir
  and, outside the data directory, pg_read_server_files``: the configuration
  files, when the tool cannot read them on the host and reads them through the
  server. ``pg_monitor`` does not give them. Without superuser, the role needs
  EXECUTE on ``pg_read_file(text, bigint, bigint)``,
  ``pg_read_file(text, bigint, bigint, boolean)``,
  ``pg_stat_file(text, boolean)`` and ``pg_ls_dir(text)``, and also
  ``pg_read_server_files`` for files outside the data directory.

The tool also connects to every database it summarizes. A database that does
not accept connections is skipped with a warning, and the Databases section
lists it as not connected. A connection attempt is limited to 10 seconds, or to
the value of ``PGCONNECT_TIMEOUT``.

The estimated bloat is shown only for the tables that the role can read.

Passwords found in the settings and in the configuration files are masked.

Saving and reading samples
--------------------------

``--save-samples`` writes all the data used for the report to a directory,
and ``--read-samples`` builds the same report from that directory without a
connection to the server. Send the directory to somebody else to let them read
the report without access to your server. The directory must be empty or must
not exist yet: the tool refuses to write into a directory that already has
files.

.. code-block:: bash

   pt-pg-summary --save-samples /tmp/samples
   pt-pg-summary --read-samples /tmp/samples

Options
=======

``--config``
  List of Percona Toolkit configuration file(s) separated by a comma without an equal sign. Must be a first flag. Uses default config file locations if not specified.

``--help``
  Show help message and exit.

``--version``
  Show application version and exit.

``--version-check``
  Check for updates (enabled by default).

``--no-version-check``
  Disable update checks.

``--databases``
  Summarizes this comma-separated list of databases.

  All if not specified.

``-h``, ``--host``
  Host or local Unix socket directory for connection.

``-W``, ``--password``
  Password to use when connecting.

  If the value is omitted, the tool prompts for the password.

``-p``, ``--port``
  Port number to use for connection.

``--sleep``
  Seconds to sleep when gathering status counters.

  Sleeps 10 seconds if not provided.

``-U``, ``--username``
  User for login if not current user.

``--disable-ssl``
  Disable SSL for the connection.

  Enabled by default.

``--save-samples``
  Save the data files used to generate the summary in this directory.

  The directory must be empty or must not exist. The tool stops with an error
  if it already has files.

``--read-samples``
  Create a report from the files found in this directory.

  The tool does not connect to a server with this option.

``-l``, ``--log-level``
  Specifies the log level:
  ``panic``, ``fatal``, ``error``, ``warn``, ``info``, ``debug``

  Default: ``warn``.

``--verbose``
  Show verbose log. Same as ``--log-level info``.

``--debug``
  Show debug information in the logs. Same as ``--log-level debug``.

Output example
==============

The example below shows the primary of a PostgreSQL 18 cluster with two
replicas. The names and the values are made up.

.. code-block:: none

    # Percona Toolkit PostgreSQL Summary Report ##################
                  System time | 2026-12-08 16:51:14 UTC (local TZ: UTC +0000)
    # Instances ##################################################
     Port  Data Directory          Socket Dir       PID
     ====  ======================  ===============  ======
     5432  /var/lib/pgsql/18/data  /run/postgresql  5874 *
     5434  /srv/pg16               -                812
        -  -                       -                813
    # PostgreSQL Executable ######################################
           Path to executable | /usr/pgsql-18/bin/postgres
                      Version | 18.7
    # Report On Port 5432 ########################################
                         User | postgres (socket /run/postgresql)
                         Time | 2026-12-08 16:51:14 (UTC)
                     Hostname | node0
                      Version | PostgreSQL 18.7
                     Built On | x86_64-pc-linux-gnu, gcc (GCC) 8.5.0 20210514 (Red Hat 8.5.0-31)
                      Started | 2026-12-06 13:37 (up 2+03:13:40)
                    Databases | 5
                      Datadir | /var/lib/pgsql/18/data
                    Processes | 5 connected, 2 active
                  Replication | Is not a replica, has 2 replicas connected
                      Pidfile | /var/lib/pgsql/18/data/postmaster.pid (exists)
    # Replica Hosts ##############################################
     Application  Client Address  State      Sync   Replay Lag (bytes)  Replay Lag (time)  Write Lag (time)  Flush Lag (time)
     ===========  ==============  =========  =====  ==================  =================  ================  ================
     node1        172.22.0.3      streaming  async                   0  -                  -                 -
     node2        172.22.0.4      streaming  sync            171000000  00:00:07.5         00:00:00.00012    00:00:00.00034
    # Connected clients ##########################################
     User Name  Database  Client Address  State   Count
     =========  ========  ==============  ======  =====
     app        app       172.22.0.9      active      2
     app        app       172.22.0.9      idle        2
     postgres   postgres  -               idle        1
    # Wait events ################################################
     Wait Event Type  Wait Event        Count
     ===============  ================  =====
     Client           ClientRead            3
     (on CPU)         -                     1
     Activity         CheckpointerMain      1
     Activity         WalSenderMain         1
     Lock             transactionid         1

     Database  Wait Event Type  Wait Event     Count
     ========  ===============  =============  =====
     app       Client           ClientRead         2
     app       (on CPU)         -                  1
     app       Lock             transactionid      1
     postgres  Client           ClientRead         1
    # Counters diff after 10 seconds #############################
     Database  Numbackends  XactCommit  XactRollback  BlksRead  BlksHit  TupReturned  TupFetched  TupInserted  TupUpdated  TupDeleted  Conflicts  TempFiles  TempBytes  Deadlocks
     ========  ===========  ==========  ============  ========  =======  ===========  ==========  ===========  ==========  ==========  =========  =========  =========  =========
     (shared)            0           0             0         0       40           10           5            0           0           0          0          0          0          0
     app                 7         250             1        30   900000    171000000         100            5           1           0          0          0          0          1
    # Databases ##################################################
     Name             Size     Age  Encoding  Collation    Connections
     ============  =======  ======  ========  ===========  ===========
     app           1536 MB  171000  UTF8      icu: en-US             7
     café_history  7823 kB     812  LATIN1    builtin: C             0
     noconn        6836 kB     812  UTF8      en_US.UTF-8            0
     postgres      7823 kB     812  UTF8      en_US.UTF-8            1
     private             -     812  UTF8      en_US.UTF-8            0
    (sizes not readable: needs CONNECT, pg_monitor or superuser)
    noconn: not connected: connections not allowed
    private: not connected: needs CONNECT on the database
    # Tablespaces ################################################
     Name        Owner     Location         Size
     ==========  ========  ============  =======
     fast        app       /mnt/nvme/pg  1024 MB
     pg_default  postgres  -             2048 MB
    # Extensions #################################################
     Database  Name                Installed  Default  Note
     ========  ==================  =========  =======  ================
     app       pg_stat_statements  1.10       1.12     update available
     app       pg_tde              2.1        2.1
     app       plpgsql             1.0        1.0
    # Noteworthy Technologies ####################################
        Prepared transactions | Yes (1)
             Temporary tables | Yes (2)
                LISTEN/NOTIFY | Yes (last query is LISTEN in 2 sessions, queue 1.23% used)
           Partitioned tables | Yes (3)
               Foreign tables | No
                 Publications | Yes (1)
                Subscriptions | No
                Not collected | noconn (connections not allowed), private (needs CONNECT on the database)
    # Key Features ###############################################
               Data checksums | on
                          JIT | on
                    io_method | worker
    Logical replication slots | 1
                      Pub/Sub | 1 publications, 0 subscriptions
                Not collected | noconn (connections not allowed), private (needs CONNECT on the database)
    # Security ###################################################
                        Users | 4 login roles, 1 superuser, 1 w/o pw, 1 md5 pw, 2 scram pw
          password_encryption | scram-sha-256
                          SSL | off
                     hba_file | 13 rules (md5, peer, scram-sha-256), 1 with errors
    # Encryption #################################################
               pg_tde preload | yes
               WAL encryption | on
     Database  pg_tde  Encrypted relations
     ========  ======  ===================
     app       2.1                       3
    noconn: not connected: connections not allowed
    private: not connected: needs CONNECT on the database
    # WAL ########################################################
                    WAL files | 29
                   Total Size | 464 MB
                    wal_level | logical
                 archive_mode | on
                     Archiver | 12 archived, 3 failed
           synchronous_commit | on
                summarize_wal | off
              max_wal_senders | 10
     Slot    Type      Active  Retained WAL
     ======  ========  ======  ============
     cdc     logical   true        56 bytes
     node3   physical  false        3072 MB
     unused  physical  false              -
    # HA #########################################################
                      Patroni | cluster main
     Member  Host        Role     State      Lag (bytes)
     ======  ==========  =======  =========  ===========
     node0   172.22.0.2  leader   running              -
     node1   172.22.0.3  replica  streaming            0
     node2   172.22.0.4  replica  streaming    171000000
     node3   172.22.0.5  replica  stopped        unknown
    # Vacuum #####################################################
                   autovacuum | on
       autovacuum_max_workers | 3
           autovacuum_naptime | 1min
    autovacuum_vacuum_scale_factor | 0.2
    autovacuum_freeze_max_age | 200000000
     Database      Table            XID Age  % of Freeze Max  Last Vacuum       Last Analyze
     ============  =============  =========  ===============  ================  ================
     app           public.events  171000000            85.5%  2026-12-07 03:15  2026-12-07 03:15
     app           public.t1            999             0.0%  -                 -
     app           public.t2            998             0.0%  -                 -
     app           public.t3            997             0.0%  -                 -
     app           public.t4            996             0.0%  -                 -
     app           public.t5            995             0.0%  -                 -
     app           public.t6            994             0.0%  -                 -
     café_history  public.menu          812             0.0%  -                 2026-12-01 10:00
     café_history  public.m1            499             0.0%  -                 -
     café_history  public.m2            498             0.0%  -                 -
    # Top 10 biggest tables ######################################
     Database      Table             Size       Live  Dead      Est. Bloat  Last Vacuum       Last Analyze
     ============  =============  =======  =========  ====  ==============  ================  ================
     app           public.events  1229 MB  171000000  1200    48 kB (0.8%)  2026-12-07 03:15  2026-12-07 03:15
     café_history  public.menu      64 kB        100     0  0 bytes (0.0%)  -                 2026-12-01 10:00
     app           public.new       16 kB          0     0               -  -                 -
    # TOAST ######################################################
     Database  Table          TOAST Size  % of Total
     ========  =============  ==========  ==========
     app       public.events      307 MB       25.0%
    # Lock summary ###############################################
     Mode             Granted  Count
     ===============  =======  =====
     AccessShareLock  true         4
     ExclusiveLock    false        1
    # Noteworthy Variables #######################################
              max_connections | 200
               shared_buffers | 128MB
                     work_mem | 4MB
                   autovacuum | on
       autovacuum_max_workers | 3
     shared_preload_libraries | pg_stat_statements, "pg_tde"
    log_min_duration_statement | 250ms
                 archive_mode | on
                         port | 5432
                     TimeZone | UTC
                    wal_level | logical
    # Configuration File #########################################
                  Config File | /var/lib/pgsql/18/data/postgresql.conf
    max_connections = 200
    shared_buffers = 128MB
    log_line_prefix = '%m [%p] #%u '
    include_dir = 'conf.d'
                  Config File | /var/lib/pgsql/18/data/conf.d/app.conf
      work_mem = 4MB
                  Config File | /var/lib/pgsql/18/data/postgresql.auto.conf
    primary_conninfo = 'user=postgres password=xxx'
                 Command line | port = 5432
    # Memory management ##########################################
               shared_buffers | 128MB
           Shared memory size | 152MB
                   huge_pages | try
            huge_pages_status | off
       Transparent Huge Pages | madvise
    # The End ####################################################

Sections
========

The report has these sections, in this order. A section with nothing to show
prints only its title, or a short note such as ``(no locks)``. Only Replica Hosts
is left out when the server has no replicas.

* **Instances**

  The PostgreSQL instances running on the host, with port, data directory,
  socket directory and PID. The instance that is reported is marked with ``*``.

* **PostgreSQL Executable**

  Path and version of the ``postgres`` binary.

* **Report On Port**

  User and endpoint of the connection, time, host name, version, build,
  start time and uptime, number of databases, data directory, connected and
  active sessions, replication role and pidfile. A replica shows the server it
  replicates from and the status of the WAL receiver.

* **Replica Hosts**

  The connected replicas with state, sync mode, the replay lag in bytes and
  time, and the write and flush lag in time. Shown only when the server has
  replicas.

* **Connected clients**

  Sessions by user, database, client address and state.

* **Wait events**

  Every session that has a wait event, counted by wait event type and wait
  event, whatever its state. This includes idle client sessions waiting in
  ``ClientRead`` and background processes such as the checkpointer. Active
  sessions without a wait event are counted as ``(on CPU)``. A second table
  splits the counts by database; it leaves out the background processes that
  have no database. The tool's own session is not counted.

* **Counters diff after N seconds**

  The change of the ``pg_stat_database`` counters between two snapshots taken
  ``--sleep`` seconds apart. N is the measured time between the snapshots. The
  tool runs no other queries between them, so its own work is not counted.
  Databases without changes are left out.

* **Databases**

  Size, age of the oldest transaction ID, encoding, collation and connections.

* **Tablespaces**

  Owner, location and size.

* **Extensions**

  Installed extensions in each database, their version and the available
  version.

* **Noteworthy Technologies**

  Prepared transactions, temporary tables, ``LISTEN``/``NOTIFY``, partitioned
  tables, foreign tables, publications and subscriptions. PostgreSQL does not
  show the channels of other sessions, so ``LISTEN`` is found only when it is
  the last query of a session.

* **Key Features**

  Data checksums, JIT, ``io_method`` (PostgreSQL 18), logical replication slots,
  publications and subscriptions.

* **Security**

  Login roles and the kinds of passwords, ``password_encryption``, SSL and the
  number of ``pg_hba.conf`` rules with their methods.

* **Encryption**

  Whether ``pg_tde`` is installed and which databases use it.

* **WAL**

  WAL files and size, ``wal_level``, archiving, ``synchronous_commit``,
  ``summarize_wal`` (PostgreSQL 17 and later), ``max_wal_senders`` and the
  replication slots.

* **HA**

  Patroni or repmgr, when detected: members, roles, state and lag. ``None
  detected`` otherwise. ``repmgr.nodes`` is read only when a superuser owns it.

* **Vacuum**

  Autovacuum settings and the tables closest to transaction ID wraparound.

* **Top 10 biggest tables**

  Size, live and dead tuples, estimated bloat and last vacuum and analyze of
  the biggest tables of all the summarized databases.

* **TOAST**

  The biggest TOAST relations and their share of the table.

* **Lock summary**

  Locks by mode and whether they are granted.

* **Noteworthy Variables**

  A list of the settings that matter most, and every setting that does not have
  its default value.

* **Configuration File**

  The configuration files without comments and blank lines, and the settings
  given on the command line.

* **Memory management**

  ``shared_buffers``, shared memory size (PostgreSQL 15 and later),
  ``huge_pages``, ``huge_pages_status`` (PostgreSQL 17 and later) and
  Transparent Huge Pages.

Authors
=======

Carlos Salguero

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

:program:`pt-pg-summary` 3.7.2

