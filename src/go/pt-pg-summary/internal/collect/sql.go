// This program is copyright 2019-2026 Percona LLC and/or its affiliates.
//
// THIS PROGRAM IS PROVIDED "AS IS" AND WITHOUT ANY EXPRESS OR IMPLIED
// WARRANTIES, INCLUDING, WITHOUT LIMITATION, THE IMPLIED WARRANTIES OF
// MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE.
//
// This program is free software; you can redistribute it and/or modify it under
// the terms of the GNU General Public License as published by the Free Software
// Foundation, version 2.
//
// You should have received a copy of the GNU General Public License, version 2
// along with this program; if not, see <https://www.gnu.org/licenses/>.

package collect

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"time"

	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/samples"
)

const referenceLSN = `CASE WHEN pg_is_in_recovery() THEN greatest(pg_last_wal_receive_lsn(), pg_last_wal_replay_lsn()) ELSE pg_current_wal_lsn() END`

var Global = []Source{
	{
		Name: "settings",
		Query: `SELECT name::text AS name,
       setting::text AS setting,
       unit::text AS unit,
       source::text AS source,
       sourcefile::text AS sourcefile,
       current_setting(name)::text AS value
  FROM pg_settings
 WHERE (SELECT count(set_config(limited.name, NULL, true))
          FROM pg_settings limited
         WHERE limited.name IN ('lock_timeout', 'statement_timeout', 'search_path', 'transaction_timeout')) > 0
 ORDER BY name`,
	},
	{
		Name:       "databases",
		MinVersion: 100000,
		Query: `SELECT d.datname::text AS datname,
       d.datistemplate::text AS datistemplate,
       d.datallowconn::text AS datallowconn,
       CASE WHEN has_database_privilege(d.oid, 'CONNECT') OR pg_has_role(current_user, 'pg_read_all_stats', 'USAGE')
            THEN coalesce(pg_database_size(d.oid), 0) END::text AS size_bytes,
       age(d.datfrozenxid)::text AS age,
       pg_encoding_to_char(d.encoding)::text AS encoding,
       d.datcollate::text AS datcollate,
       (to_jsonb(d)->>'datlocprovider')::text AS datlocprovider,
       coalesce(to_jsonb(d)->>'datlocale', to_jsonb(d)->>'daticulocale')::text AS datlocale,
       s.numbackends::text AS connections
  FROM pg_database d
  LEFT JOIN pg_stat_database s ON s.datid = d.oid
 ORDER BY d.datname`,
	},
	{
		Name:       "tablespaces",
		MinVersion: 100000,
		Query: `SELECT t.spcname::text AS spcname,
       pg_get_userbyid(t.spcowner)::text AS owner,
       pg_tablespace_location(t.oid)::text AS location,
       r.readable::text AS size_readable,
       CASE WHEN r.readable THEN pg_tablespace_size(t.oid) END::text AS size_bytes
  FROM pg_tablespace t,
       LATERAL (SELECT has_tablespace_privilege(t.oid, 'CREATE') OR pg_has_role(current_user, 'pg_read_all_stats', 'USAGE')
                       OR t.oid = (SELECT dattablespace FROM pg_database WHERE datname = current_database()) AS readable) r
 ORDER BY t.spcname`,
	},
	{
		Name:       "activity",
		MinVersion: 100000,
		Query: `SELECT pid::text AS pid,
       usename::text AS usename,
       datname::text AS datname,
       host(client_addr)::text AS client_addr,
       application_name::text AS application_name,
       state::text AS state,
       wait_event_type::text AS wait_event_type,
       wait_event::text AS wait_event,
       backend_type::text AS backend_type
  FROM pg_stat_activity
 WHERE pid <> pg_backend_pid()
 ORDER BY pid`,
	},
	{
		Name:       "replication",
		MinVersion: 100000,
		Query: `SELECT r.application_name::text AS application_name,
       host(r.client_addr)::text AS client_addr,
       r.state::text AS state,
       r.sync_state::text AS sync_state,
       pg_wal_lsn_diff(greatest(` + referenceLSN + `, r.sent_lsn), r.sent_lsn)::text AS sent_lag_bytes,
       pg_wal_lsn_diff(greatest(` + referenceLSN + `, r.write_lsn), r.write_lsn)::text AS write_lag_bytes,
       pg_wal_lsn_diff(greatest(` + referenceLSN + `, r.flush_lsn), r.flush_lsn)::text AS flush_lag_bytes,
       pg_wal_lsn_diff(greatest(` + referenceLSN + `, r.replay_lsn), r.replay_lsn)::text AS replay_lag_bytes,
       r.write_lag::text AS write_lag,
       r.flush_lag::text AS flush_lag,
       r.replay_lag::text AS replay_lag
  FROM pg_stat_replication r
 ORDER BY r.application_name, r.client_addr, r.pid`,
	},
	{
		Name:       "wal-receiver",
		MinVersion: 110000,
		Query: `SELECT status::text AS status,
       sender_host::text AS sender_host,
       sender_port::text AS sender_port
  FROM pg_stat_wal_receiver`,
	},
	{
		Name:       "features",
		MinVersion: 100000,
		Query: `SELECT (SELECT count(*) FROM pg_prepared_xacts)::text AS prepared_xacts,
       (SELECT count(*) FROM pg_subscription)::text AS subscriptions`,
	},
	{
		Name:       "notify",
		MinVersion: 100000,
		Query: `SELECT pg_notification_queue_usage()::text AS queue_usage,
       (SELECT count(*) FROM pg_stat_activity
         WHERE pid <> pg_backend_pid() AND query ~* '^\s*listen\s')::text AS listeners,
       pg_has_role(current_user, 'pg_read_all_stats', 'USAGE')::text AS can_see_queries`,
	},
	{
		Name:       "wal-files",
		MinVersion: 100000,
		Query: `SELECT count(*)::text AS files,
       coalesce(sum(size), 0)::text AS total_bytes
  FROM pg_ls_waldir()
 WHERE name ~ '^[0-9A-F]{24}$'`,
	},
	{
		Name:       "archiver",
		MinVersion: 100000,
		Query: `SELECT archived_count::text AS archived_count,
       failed_count::text AS failed_count,
       last_archived_wal::text AS last_archived_wal,
       last_failed_wal::text AS last_failed_wal
  FROM pg_stat_archiver`,
	},
	{
		Name:       "slots",
		MinVersion: 130000,
		Query: `SELECT s.slot_name::text AS slot_name,
       s.plugin::text AS plugin,
       s.slot_type::text AS slot_type,
       s.database::text AS database,
       s.active::text AS active,
       s.wal_status::text AS wal_status,
       pg_wal_lsn_diff(greatest(` + referenceLSN + `, s.restart_lsn), s.restart_lsn)::text AS retained_bytes
  FROM pg_replication_slots s
 ORDER BY s.slot_name`,
	},
	{
		Name: "locks",
		Query: `SELECT mode::text AS mode,
       granted::text AS granted,
       count(*)::text AS count
  FROM pg_locks
 WHERE pid IS DISTINCT FROM pg_backend_pid()
 GROUP BY mode, granted
 ORDER BY mode, granted`,
	},
	{
		Name:       "roles",
		MinVersion: 100000,
		Query: `SELECT (SELECT count(*) FROM pg_roles WHERE rolcanlogin)::text AS login_roles,
       (SELECT count(*) FROM pg_roles WHERE rolsuper)::text AS superusers`,
	},
	{
		Name:       "role-passwords",
		MinVersion: 100000,
		Query: `SELECT count(*) FILTER (WHERE rolpassword IS NULL)::text AS no_password,
       count(*) FILTER (WHERE rolpassword LIKE 'md5%')::text AS md5_password,
       count(*) FILTER (WHERE rolpassword LIKE 'SCRAM-SHA-256$%')::text AS scram_password
  FROM pg_authid
 WHERE rolcanlogin`,
	},
	{
		Name:       "hba",
		MinVersion: 100000,
		Query: `SELECT count(*) FILTER (WHERE error IS NULL)::text AS rules,
       coalesce(string_agg(DISTINCT auth_method, ', ' ORDER BY auth_method) FILTER (WHERE error IS NULL), '')::text AS methods,
       count(*) FILTER (WHERE error IS NOT NULL)::text AS errors
  FROM pg_hba_file_rules`,
	},
	{
		Name: "server",
		Query: `SELECT version()::text AS version,
       current_setting('server_version_num')::text AS server_version_num,
       pg_postmaster_start_time()::text AS postmaster_start_time,
       pg_backend_pid()::text AS backend_pid,
       (SELECT floor(extract(epoch FROM backend_start))::bigint::text
          FROM pg_stat_get_activity(pg_backend_pid())) AS backend_start_epoch,
       now()::text AS now,
       pg_is_in_recovery()::text AS is_in_recovery,
       host(inet_server_addr())::text AS server_addr,
       inet_server_port()::text AS server_port,
       current_user::text AS current_user`,
	},
}

var PerDatabase = []Source{
	{
		Name:       "extensions",
		MinVersion: 100000,
		PerDB:      true,
		Query: `SELECT e.extname::text AS extname,
       e.extversion::text AS extversion,
       a.default_version::text AS default_version
  FROM pg_extension e
  LEFT JOIN pg_available_extensions a ON a.name = e.extname
 ORDER BY e.extname`,
	},
	{
		Name:       "features",
		MinVersion: 100000,
		PerDB:      true,
		Query: `SELECT (SELECT count(*) FROM pg_class WHERE relpersistence = 't' AND relkind IN ('r', 'p') AND relnamespace <> pg_my_temp_schema())::text AS temp_tables,
       (SELECT count(*) FROM pg_class WHERE relkind = 'p')::text AS partitioned_tables,
       (SELECT count(*) FROM pg_class WHERE relkind = 'f')::text AS foreign_tables,
       (SELECT count(*) FROM pg_publication)::text AS publications`,
	},
	{
		Name:       "tde",
		MinVersion: 100000,
		PerDB:      true,
		Query: `SELECT count(*)::text AS encrypted_relations
  FROM pg_class c
  JOIN pg_am a ON a.oid = c.relam
 WHERE a.amname IN ('tde_heap', 'tde_heap_basic')
   AND c.relkind IN ('r', 'm')`,
	},
	{
		Name:       "repmgr",
		MinVersion: 100000,
		PerDB:      true,
		Requires:   "SELECT CASE WHEN NOT r.rolsuper THEN 'repmgr.nodes is not owned by a superuser' END AS missing FROM pg_class c JOIN pg_roles r ON r.oid = c.relowner WHERE c.oid = to_regclass('repmgr.nodes')",
		Query: `SELECT node_id::text AS node_id,
       node_name::text AS node_name,
       type::text AS type,
       upstream_node_id::text AS upstream_node_id,
       active::text AS active
  FROM repmgr.nodes
 ORDER BY node_id`,
	},
	{
		Name:       "top-tables",
		MinVersion: 100000,
		PerDB:      true,
		Query: `WITH t AS (
  SELECT c.oid, n.nspname, c.relname, c.reltuples, c.relpages, c.reloptions,
         pg_total_relation_size(c.oid) AS total_bytes
    FROM pg_class c
    JOIN pg_namespace n ON n.oid = c.relnamespace
   WHERE c.relkind IN ('r', 'p', 'm')
     AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')
     AND n.nspname !~ '^pg_(toast_)?temp_'
   ORDER BY total_bytes DESC, n.nspname, c.relname
   LIMIT 10
), a AS (
  SELECT t.oid,
         current_setting('block_size')::numeric AS bs,
         CASE WHEN version() ~ 'mingw32|64-bit|x86_64|ppc64|ia64|amd64' THEN 8 ELSE 4 END AS ma,
         coalesce(substring(array_to_string(t.reloptions, ' ') FROM 'fillfactor=([0-9]+)')::int, 100) AS fillfactor,
         23 + CASE WHEN max(coalesce(s.null_frac, 0)) > 0 THEN (7 + count(s.attname)) / 8 ELSE 0 END
            + CASE WHEN bool_or(att.attname = 'oid' AND att.attnum < 0) THEN 4 ELSE 0 END AS hdr,
         sum((1 - coalesce(s.null_frac, 0)) * coalesce(s.avg_width, 0))::numeric AS data,
         count(s.attname) > 0
           AND count(s.attname) = count(*) FILTER (WHERE att.attnum > 0)
           AND NOT bool_or(att.atttypid = 'pg_catalog.name'::regtype) AS has_stats
    FROM t
    JOIN pg_attribute att ON att.attrelid = t.oid AND NOT att.attisdropped
    LEFT JOIN pg_stats s ON s.schemaname = t.nspname AND s.tablename = t.relname
                        AND s.attname = att.attname AND NOT s.inherited
   GROUP BY t.oid, t.reloptions
), e AS (
  SELECT t.oid, a.bs,
         CASE WHEN a.has_stats AND t.reltuples >= 0 THEN
           greatest(t.relpages - ceil(t.reltuples::numeric / ((a.bs - 24) * a.fillfactor
             / (100 * (4 + a.hdr + a.data + 2 * a.ma
                       - CASE WHEN a.hdr % a.ma = 0 THEN a.ma ELSE a.hdr % a.ma END
                       - CASE WHEN ceil(a.data)::int % a.ma = 0 THEN a.ma ELSE ceil(a.data)::int % a.ma END)))), 0)
         END AS bloat_pages
    FROM t
    JOIN a ON a.oid = t.oid
)
SELECT (t.nspname || '.' || t.relname)::text AS table_name,
       t.total_bytes::text AS total_bytes,
       s.n_live_tup::text AS live_tuples,
       s.n_dead_tup::text AS dead_tuples,
       (e.bloat_pages * e.bs)::bigint::text AS bloat_bytes,
       round(100 * e.bloat_pages / greatest(t.relpages, 1), 1)::text AS bloat_pct,
       greatest(s.last_vacuum, s.last_autovacuum)::text AS last_vacuum,
       greatest(s.last_analyze, s.last_autoanalyze)::text AS last_analyze
  FROM t
  LEFT JOIN e ON e.oid = t.oid
  LEFT JOIN pg_stat_all_tables s ON s.relid = t.oid
 ORDER BY t.total_bytes DESC, 1`,
	},
	{
		Name:       "vacuum",
		MinVersion: 100000,
		PerDB:      true,
		Query: `SELECT CASE WHEN o.oid IS NOT NULL THEN ons.nspname || '.' || o.relname || ' (TOAST)'
            ELSE n.nspname || '.' || c.relname END::text AS table_name,
       age(c.relfrozenxid)::text AS xid_age,
       greatest(s.last_vacuum, s.last_autovacuum)::text AS last_vacuum,
       greatest(s.last_analyze, s.last_autoanalyze)::text AS last_analyze
  FROM pg_class c
  JOIN pg_namespace n ON n.oid = c.relnamespace
  LEFT JOIN pg_class o ON c.relkind = 't' AND o.reltoastrelid = c.oid
  LEFT JOIN pg_namespace ons ON ons.oid = o.relnamespace
  LEFT JOIN pg_stat_all_tables s ON s.relid = c.oid
 WHERE c.relkind IN ('r', 'm', 't')
   AND c.relfrozenxid <> '0'
 ORDER BY age(c.relfrozenxid) DESC, 1
 LIMIT 10`,
	},
	{
		Name:       "toast",
		MinVersion: 100000,
		PerDB:      true,
		Query: `SELECT (n.nspname || '.' || c.relname)::text AS table_name,
       pg_total_relation_size(c.reltoastrelid)::text AS toast_bytes,
       pg_total_relation_size(c.oid)::text AS total_bytes
  FROM pg_class c
  JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE c.relkind IN ('r', 'm')
   AND c.reltoastrelid <> 0
   AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')
   AND n.nspname !~ '^pg_(toast_)?temp_'
   AND pg_relation_size(c.reltoastrelid) > 0
 ORDER BY pg_total_relation_size(c.reltoastrelid) DESC, 1
 LIMIT 10`,
	},
}

const statDatabase = `SELECT datname::text AS datname,
       numbackends::text AS numbackends,
       xact_commit::text AS xact_commit,
       xact_rollback::text AS xact_rollback,
       blks_read::text AS blks_read,
       blks_hit::text AS blks_hit,
       tup_returned::text AS tup_returned,
       tup_fetched::text AS tup_fetched,
       tup_inserted::text AS tup_inserted,
       tup_updated::text AS tup_updated,
       tup_deleted::text AS tup_deleted,
       conflicts::text AS conflicts,
       temp_files::text AS temp_files,
       temp_bytes::text AS temp_bytes,
       deadlocks::text AS deadlocks,
       extract(epoch FROM clock_timestamp())::text AS sampled_at
  FROM pg_stat_database
 ORDER BY datname NULLS FIRST`

func maskSecretSettings(r *samples.Rows) {
	for i, row := range r.Rows {
		if name := r.Get(i, "name"); name == nil || !samples.IsSecretSetting(*name) {
			continue
		}
		for _, col := range []string{"setting", "value"} {
			if c := r.Col(col); c >= 0 && c < len(row) && row[c] != nil {
				masked := "xxx"
				row[c] = &masked
			}
		}
	}
}

const (
	limits = `SET LOCAL lock_timeout = '3s'; SET LOCAL statement_timeout = '60s'; SET LOCAL search_path = '';
SELECT set_config(name, '0', true) FROM pg_settings WHERE name = 'transaction_timeout'`
	maxStatsAge = 500 * time.Millisecond
)

func QueryRows(db *sql.DB, query string) *samples.Rows {
	var out *samples.Rows
	err := readOnly(db, func(tx *sql.Tx) (err error) {
		out, err = queryRows(tx, query)
		return err
	})
	if err != nil {
		return &samples.Rows{Error: err.Error()}
	}
	return out
}

func readOnly(db *sql.DB, run func(tx *sql.Tx) error) error {
	tx, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(limits); err == nil {
		err = run(tx)
	}
	if err == nil {
		err = tx.Commit()
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return errors.New(samples.SlowQuery)
	}
	return err
}

func queryRows(tx *sql.Tx, query string) (*samples.Rows, error) {
	rows, err := tx.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := &samples.Rows{Columns: cols}
	vals := make([]sql.NullString, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := make([]*string, len(cols))
		for i, v := range vals {
			if v.Valid {
				s := samples.MaskSecrets(v.String)
				row[i] = &s
			}
		}
		out.Rows = append(out.Rows, row)
	}
	return out, rows.Err()
}
