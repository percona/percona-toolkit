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

The report below was made on the primary of a PostgreSQL 18 server with two
databases and a replica. The host name, paths and time zone are anonymized.

.. code-block:: none

    # Percona Toolkit PostgreSQL Summary Report ##################
                  System time | 2026-12-21 14:25:39 UTC (local TZ: UTC +0000)
    # Instances ##################################################
      Port  Data Directory          Socket Dir                 PID
     =====  ======================  ====================  ========
     54180  /var/lib/pgsql/18/data  /var/run/postgresql    338013 *
    # PostgreSQL Executable ######################################
           Path to executable | /usr/bin/postgres
                      Version | 18.3
    # Report On Port 54180 #######################################
                         User | postgres (socket /var/run/postgresql)
                         Time | 2026-12-21 14:25:39 (UTC)
                     Hostname | db1.example.com
                      Version | PostgreSQL 18.3
                     Built On | x86_64-redhat-linux-gnu, gcc (GCC) 16.2.1 20260819 (Red Hat 16.2.1-2)
                      Started | 2026-12-21 14:25 (up 0+00:00:35)
                    Databases | 6
                      Datadir | /var/lib/pgsql/18/data
                    Processes | 0 connected, 0 active
                  Replication | Is not a replica, has 1 replicas connected
                      Pidfile | /var/lib/pgsql/18/data/postmaster.pid (exists)
    # Replica Hosts ##############################################
     Application  Client Address  State      Sync   Replay Lag (bytes)  Replay Lag (time)  Write Lag (time)  Flush Lag (time)
     ===========  ==============  =========  =====  ==================  =================  ================  ================
     walreceiver  -               streaming  async                   0  00:00:00.000752    00:00:00.000248   00:00:00.00025
    # Connected clients ##########################################
    # Wait events ################################################
     Wait Event Type  Wait Event           Count
     ===============  ===================  =====
     Activity         IoWorkerMain             3
     Activity         AutovacuumMain           1
     Activity         BgwriterMain             1
     Activity         CheckpointerMain         1
     Activity         LogicalLauncherMain      1
     Activity         WalSenderMain            1
     Activity         WalWriterMain            1
    # Counters diff after 10 seconds #############################
     Database   Numbackends  XactCommit  XactRollback  BlksRead  BlksHit  TupReturned  TupFetched  TupInserted  TupUpdated  TupDeleted  Conflicts  TempFiles  TempBytes  Deadlocks
     =========  ===========  ==========  ============  ========  =======  ===========  ==========  ===========  ==========  ==========  =========  =========  =========  =========
     (shared)             0           0             0         0      145          140          36            0           0           0          0          0          0          0
     app1                 0           9             0         0     7261        15538        3814            0           0           0          0          0          0          0
     app2                 0           9             0         0     5560        14384        3004            0           0           0          0          0          0          0
     noconn               0           0             1         0        0            0           0            0           0           0          0          0          0          0
     postgres             1          29             0         0     4961         6917        3375            0           0           0          0          0          0          0
     template1            0          28             0       341     4973         3433        2480            6         166           6          0          0          0          0
    # Databases ##################################################
     Name          Size  Age  Encoding  Collation    Connections
     =========  =======  ===  ========  ===========  ===========
     app1         15 MB   74  UTF8      en_US.UTF-8            0
     app2       7998 kB   74  UTF8      en_US.UTF-8            0
     noconn     7910 kB   74  UTF8      en_US.UTF-8            0
     postgres   7910 kB   74  UTF8      en_US.UTF-8            1
     template0  7753 kB   74  UTF8      en_US.UTF-8            0
     template1  7753 kB   74  UTF8      en_US.UTF-8            0
    noconn: not connected: connections not allowed
    # Tablespaces ################################################
     Name        Owner     Location    Size
     ==========  ========  ========  ======
     pg_default  postgres  -          53 MB
     pg_global   postgres  -         548 kB
    # Extensions #################################################
    (no extensions besides plpgsql)
    # Noteworthy Technologies ####################################
        Prepared transactions | No
             Temporary tables | No
                LISTEN/NOTIFY | No
           Partitioned tables | Yes (1)
               Foreign tables | No
                 Publications | No
                Subscriptions | No
    # Key Features ###############################################
               Data checksums | on
                          JIT | on
                    io_method | worker
    Logical replication slots | 0
                      Pub/Sub | 0 publications, 0 subscriptions
    # Security ###################################################
                        Users | 2 login roles, 1 superuser, 1 w/o pw, 0 md5 pw, 1 scram pw
          password_encryption | scram-sha-256
                          SSL | off
                     hba_file | 6 rules (trust)
    # Encryption #################################################
    pg_tde not installed
    # WAL ########################################################
                    WAL files | 3
                   Total Size | 48 MB
                    wal_level | replica
                 archive_mode | off
                     Archiver | 0 archived, 0 failed
           synchronous_commit | on
                summarize_wal | off
              max_wal_senders | 10
    # HA #########################################################
    None detected
    # Vacuum #####################################################
                   autovacuum | on
       autovacuum_max_workers | 3
           autovacuum_naptime | 1min
    autovacuum_vacuum_scale_factor | 0.2
    autovacuum_freeze_max_age | 200000000
     Database  Table                                               XID Age  % of Freeze Max  Last Vacuum  Last Analyze
     ========  ==================================================  =======  ===============  ===========  ================
     app1      information_schema.sql_features                          74             0.0%  -            2026-12-21 14:18
     app1      information_schema.sql_features (TOAST)                  74             0.0%  -            -
     app1      information_schema.sql_implementation_info               74             0.0%  -            2026-12-21 14:18
     app1      information_schema.sql_implementation_info (TOAST)       74             0.0%  -            -
     app1      information_schema.sql_parts                             74             0.0%  -            2026-12-21 14:18
     app1      information_schema.sql_parts (TOAST)                     74             0.0%  -            -
     app1      information_schema.sql_sizing                            74             0.0%  -            2026-12-21 14:18
     app1      information_schema.sql_sizing (TOAST)                    74             0.0%  -            -
     app1      pg_catalog.pg_aggregate                                  74             0.0%  -            2026-12-21 14:18
     app1      pg_catalog.pg_aggregate (TOAST)                          74             0.0%  -            -
    # Top 10 biggest tables ######################################
     Database  Table                        Size   Live  Dead      Est. Bloat  Last Vacuum       Last Analyze
     ========  ========================  =======  =====  ====  ==============  ================  ================
     app1      public.big_events         6424 kB  20000     0    48 kB (0.8%)  2026-12-21 14:25  2026-12-21 14:25
     app1      public.measurements_2025   152 kB   2655     0  0 bytes (0.0%)  2026-12-21 14:25  2026-12-21 14:25
     app1      public.customers           136 kB   1000     0  0 bytes (0.0%)  -                 2026-12-21 14:25
     app1      public.measurements_2026   136 kB   2345     0  0 bytes (0.0%)  2026-12-21 14:25  2026-12-21 14:25
     app2      public.notes                32 kB    100     0               -  -                 -
     app1      public.measurements       0 bytes      0     0               -  -                 2026-12-21 14:18
    # TOAST ######################################################
    (no TOAST data)
    # Lock summary ###############################################
    (no locks)
    # Noteworthy Variables #######################################
              max_connections | 100
               shared_buffers | 128MB
         effective_cache_size | 4GB
                     work_mem | 4MB
         maintenance_work_mem | 64MB
                  wal_buffers | 4MB
                 max_wal_size | 1GB
                 min_wal_size | 80MB
           checkpoint_timeout | 5min
    checkpoint_completion_target | 0.9
             random_page_cost | 4
     effective_io_concurrency | 16
         max_worker_processes | 8
         max_parallel_workers | 8
    max_parallel_workers_per_gather | 2
                   autovacuum | on
       autovacuum_max_workers | 3
    default_statistics_target | 100
     shared_preload_libraries |
    log_min_duration_statement | -1
              track_io_timing | on
      autovacuum_worker_slots | 16
    default_text_search_config | pg_catalog.english
    dynamic_shared_memory_type | posix
                  lc_messages | en_US.UTF-8
                  lc_monetary | en_US.UTF-8
                   lc_numeric | en_US.UTF-8
                      lc_time | en_US.UTF-8
             listen_addresses | localhost
                 log_filename | postgresql-%a.log
             log_rotation_age | 1d
                 log_timezone | UTC
     log_truncate_on_rotation | on
            logging_collector | on
              max_wal_senders | 10
                         port | 54180
                  ssl_ciphers | PROFILE=SYSTEM
                     TimeZone | UTC
      unix_socket_directories | /var/run/postgresql
                    wal_level | replica
    # Configuration File #########################################
                  Config File | /var/lib/pgsql/18/data/postgresql.conf
    max_connections = 100
    ssl_ciphers = 'PROFILE=SYSTEM'
    shared_buffers = 128MB
    dynamic_shared_memory_type = posix
    max_wal_size = 1GB
    min_wal_size = 80MB
    logging_collector = on
    log_filename = 'postgresql-%a.log'
    log_rotation_age = 1d
    log_truncate_on_rotation = on
    log_timezone = 'UTC'
    autovacuum_worker_slots = 16
    datestyle = 'iso, mdy'
    timezone = 'UTC'
    lc_messages = 'en_US.UTF-8'
    lc_monetary = 'en_US.UTF-8'
    lc_numeric = 'en_US.UTF-8'
    lc_time = 'en_US.UTF-8'
    default_text_search_config = 'pg_catalog.english'
    wal_level = replica
    track_io_timing = on
    max_wal_senders = 10
    shared_preload_libraries = ''
                  Config File | /var/lib/pgsql/18/data/postgresql.auto.conf
                 Command line | listen_addresses = localhost
                 Command line | port = 54180
                 Command line | unix_socket_directories = /var/run/postgresql
    # Memory management ##########################################
               shared_buffers | 128MB
           Shared memory size | 150MB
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

  The connected replicas with state, sync mode and the write, flush and replay
  lag, in bytes and time. Shown only when the server has replicas.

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

