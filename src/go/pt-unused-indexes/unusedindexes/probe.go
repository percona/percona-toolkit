// This program is copyright 2026 Percona LLC and/or its affiliates.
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

package unusedindexes

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// Queryer is what the probes need from *sql.DB or *sql.Conn.
type Queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// queryMaps runs a query and returns its rows as maps keyed by lower-case column name. It scans every column as
// text, so it works for SHOW statements whose columns differ between versions.
func queryMaps(ctx context.Context, db Queryer, query string, args ...any) ([]map[string]string, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var out []map[string]string
	for rows.Next() {
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := make(map[string]string, len(cols))
		for i, c := range cols {
			if vals[i].Valid {
				m[strings.ToLower(c)] = vals[i].String
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// variable reads one global variable or status value with SHOW, which returns no row (not an error) when the
// server does not have it.
func variable(ctx context.Context, db Queryer, show, name string) string {
	rows, err := queryMaps(ctx, db, fmt.Sprintf("SHOW GLOBAL %s LIKE '%s'", show, name))
	if err != nil || len(rows) == 0 {
		return ""
	}
	return rows[0]["value"]
}

func atoi64(s string) int64 {
	n, _ := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	return n
}

// Probe reads the server's identity, uptime and the pointers to the rest of its topology. Only the first query
// is required; the others fail on servers that lack the feature (no replication, no Galera, not Aurora) or when
// a privilege is missing, and then leave their fields empty.
func Probe(ctx context.Context, db Queryer) (Meta, error) {
	var m Meta
	rows, err := queryMaps(ctx, db, "SELECT @@server_id AS server_id, @@port AS port, @@hostname AS hostname, "+
		"@@version AS version, @@version_comment AS version_comment")
	if err != nil {
		return m, err
	}
	if len(rows) == 1 {
		r := rows[0]
		m.ServerID, m.Port = atoi64(r["server_id"]), int(atoi64(r["port"]))
		m.Hostname, m.Version, m.VersionComment = r["hostname"], r["version"], r["version_comment"]
	}
	m.ServerUUID = variable(ctx, db, "VARIABLES", "server_uuid") // MariaDB has none
	m.ReportHost = variable(ctx, db, "VARIABLES", "report_host")
	m.Uptime = atoi64(variable(ctx, db, "STATUS", "Uptime"))

	// Replication sources, every channel (MariaDB lists its named connections only with SHOW ALL SLAVES STATUS).
	for _, q := range []string{"SHOW ALL SLAVES STATUS", "SHOW REPLICA STATUS", "SHOW SLAVE STATUS"} {
		rows, err := queryMaps(ctx, db, q)
		if err != nil {
			continue
		}
		for _, r := range rows {
			host := first(r["source_host"], r["master_host"])
			port := int(atoi64(first(r["source_port"], r["master_port"])))
			if host != "" {
				m.Sources = append(m.Sources, Addr{host, port})
			}
		}
		break
	}

	// Replicas that set report_host.
	for _, q := range []string{"SHOW REPLICAS", "SHOW SLAVE HOSTS"} {
		rows, err := queryMaps(ctx, db, q)
		if err != nil {
			continue
		}
		for _, r := range rows {
			if host := r["host"]; host != "" {
				m.Replicas = append(m.Replicas, Addr{host, int(atoi64(r["port"]))})
			}
		}
		break
	}

	// Replicas connected right now (needs PROCESS to see other users' threads).
	m.DumpThreads = -1
	if rows, err := queryMaps(ctx, db, "SHOW FULL PROCESSLIST"); err == nil {
		seen := map[string]bool{}
		m.DumpThreads = 0
		for _, r := range rows {
			if !strings.HasPrefix(r["command"], "Binlog Dump") {
				continue
			}
			m.DumpThreads++
			host := r["host"]
			if h, _, err := net.SplitHostPort(host); err == nil {
				host = h
			}
			if host != "" && !seen[host] {
				seen[host] = true
				m.ReplicaClients = append(m.ReplicaClients, host)
			}
		}
	}

	// Galera / Percona XtraDB Cluster.
	if p := variable(ctx, db, "VARIABLES", "wsrep_provider"); p != "" && !strings.EqualFold(p, "none") {
		m.ClusterName = variable(ctx, db, "VARIABLES", "wsrep_cluster_name")
		for _, a := range strings.Split(variable(ctx, db, "STATUS", "wsrep_incoming_addresses"), ",") {
			if addr, ok := parseHostPort(strings.TrimSpace(a), m.Port); ok {
				m.ClusterAddresses = append(m.ClusterAddresses, addr)
			}
		}
	}

	// Aurora MySQL: every instance of the cluster, from the writer or a reader. Rows that have not been updated
	// for a while belong to deleted instances.
	for _, q := range []string{
		"SELECT SERVER_ID FROM information_schema.replica_host_status WHERE LAST_UPDATE_TIMESTAMP > NOW() - INTERVAL 5 MINUTE",
		"SELECT SERVER_ID FROM information_schema.replica_host_status",
	} {
		rows, err := queryMaps(ctx, db, q)
		if err != nil {
			continue
		}
		for _, r := range rows {
			if id := r["server_id"]; id != "" {
				m.Aurora = true
				m.AuroraIDs = append(m.AuroraIDs, id)
			}
		}
		break
	}
	return m, nil
}

func first(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// parseHostPort parses host:port, [v6]:port or host; it rejects the "AUTO" and empty values Galera can report.
func parseHostPort(s string, defPort int) (Addr, bool) {
	if s == "" || strings.EqualFold(s, "AUTO") {
		return Addr{}, false
	}
	if h, p, err := net.SplitHostPort(s); err == nil {
		n, err := strconv.Atoi(p)
		if err != nil || h == "" {
			return Addr{}, false
		}
		return Addr{h, n}, true
	}
	if defPort == 0 {
		defPort = 3306
	}
	return Addr{s, defPort}, true
}
