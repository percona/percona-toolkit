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
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	log "github.com/sirupsen/logrus"

	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/samples"
)

type Source struct {
	Name       string
	Query      string
	MinVersion int
	PerDB      bool
	Requires   string
}

type Options struct {
	Databases   []string
	Sleep       int
	ViaSocket   bool
	Host        string
	Port        int
	ToolVersion string
	Connect     func(dbname string) (*sql.DB, error)
}

type postmasterInfo struct {
	pid        int
	dataDir    string
	configFile string
}

type ServerInfo struct {
	DataDir    string
	Port       int
	SocketDirs []string
	Addr       string
}

func Run(db *sql.DB, dir *samples.Dir, opts Options) error {
	start := time.Now()

	version := serverVersion(db)
	log.Infof("PostgreSQL server_version_num: %d", version)

	got, err := runSources(db, dir, applicable(Global, version), "")
	if err != nil {
		return err
	}

	if srv := got["server"]; srv != nil && srv.Error == "" && len(srv.Rows) > 0 {
		opts.ViaSocket = srv.Get(0, "server_addr") == nil
	}
	port := reportedPort(got, opts)
	locality, pm := collectHost(dir, serverInfo(got, port), opts)
	collectConfig(db, dir, got["settings"], locality == "local", pm)

	if err := collectCounters(db, dir, opts.Sleep); err != nil {
		return err
	}

	databases := opts.Databases
	if len(databases) == 0 {
		databases = listDatabases(db)
	}
	databases, err = runPerDatabase(dir, databases, version, opts)
	if err != nil {
		return err
	}

	hostname, err := os.Hostname()
	if err != nil {
		log.Infof("Cannot get the hostname: %s", err)
	}
	pid := ""
	if pm.pid != 0 {
		pid = strconv.Itoa(pm.pid)
	}

	return dir.WriteInternal([][2]string{
		{"system_time", start.UTC().Format(time.RFC3339)},
		{"local_tz", start.Format("MST -0700")},
		{"hostname", hostname},
		{"tool_version", opts.ToolVersion},
		{"sleep", strconv.Itoa(opts.Sleep)},
		{"port", port},
		{"via_socket", strconv.FormatBool(opts.ViaSocket)},
		{"connect_host", connectHost(opts)},
		{"locality", locality},
		{"postmaster_pid", pid},
		{"databases", strings.Join(databases, ",")},
	})
}

func collectCounters(db *sql.DB, dir *samples.Dir, sleep int) error {
	var snapshots [2]*samples.Rows
	err := readOnly(db, func(tx *sql.Tx) error {
		if _, err := tx.Exec("SET LOCAL idle_in_transaction_session_timeout = 0"); err != nil {
			return err
		}
		for i, wait := range []time.Duration{maxStatsAge, time.Duration(sleep) * time.Second} {
			time.Sleep(wait)
			if _, err := tx.Exec("SELECT pg_stat_clear_snapshot()"); err != nil {
				return err
			}
			r, err := queryRows(tx, statDatabase)
			if err != nil {
				return err
			}
			snapshots[i] = r
		}
		return nil
	})
	for i, r := range snapshots {
		if r == nil {
			r = &samples.Rows{Error: err.Error()}
		}
		if err := dir.WriteRows(fmt.Sprintf("stat-database-%d", i+1), r); err != nil {
			return err
		}
	}
	return nil
}

func connectHost(opts Options) string {
	if opts.Host != "" {
		return opts.Host
	}
	if h := os.Getenv("PGHOST"); h != "" {
		return h
	}
	return "localhost"
}

func serverVersion(db *sql.DB) int {
	var version int
	err := readOnly(db, func(tx *sql.Tx) error {
		return tx.QueryRow("SHOW server_version_num").Scan(&version)
	})
	if err != nil {
		log.Warnf("Cannot get the server version: %s", err)
	}
	return version
}

func applicable(sources []Source, version int) []Source {
	var out []Source
	for _, s := range sources {
		if s.MinVersion <= version {
			out = append(out, s)
		}
	}
	return out
}

func runSources(db *sql.DB, dir *samples.Dir, sources []Source, dbname string) (map[string]*samples.Rows, error) {
	got := map[string]*samples.Rows{}
	for _, s := range sources {
		name := s.Name
		if s.PerDB {
			name = samples.FileName(s.Name, dbname)
		}
		r := guard(db, s)
		if r == nil {
			log.Debugf("Skipping %s", name)
			continue
		}
		log.Debugf("Collecting %s", name)
		if r.Error == "" {
			r = QueryRows(db, s.Query)
		}
		if s.Name == "settings" {
			maskSecretSettings(r)
		}
		if r.Error != "" {
			log.Infof("Cannot collect %s: %s", name, r.Error)
		}
		if err := dir.WriteRows(name, r); err != nil {
			return nil, err
		}
		got[s.Name] = r
	}
	return got, nil
}

func guard(db *sql.DB, s Source) *samples.Rows {
	if s.Requires == "" {
		return &samples.Rows{}
	}
	r := QueryRows(db, s.Requires)
	if r.Error != "" {
		return r
	}
	if len(r.Rows) == 0 {
		return nil
	}
	if reason := r.Get(0, "missing"); reason != nil {
		return &samples.Rows{Error: *reason}
	}
	return &samples.Rows{}
}

func listDatabases(db *sql.DB) []string {
	r := QueryRows(db, "SELECT datname::text AS datname FROM pg_database WHERE NOT datistemplate ORDER BY datname")
	if r.Error != "" {
		log.Warnf("Cannot get the list of databases: %s", r.Error)
		return nil
	}
	var out []string
	for i := range r.Rows {
		if v := r.Get(i, "datname"); v != nil {
			out = append(out, *v)
		}
	}
	return out
}

func runPerDatabase(dir *samples.Dir, databases []string, version int, opts Options) ([]string, error) {
	sources := applicable(PerDatabase, version)
	if len(sources) == 0 {
		return databases, nil
	}
	var done []string
	for _, name := range databases {
		conn, err := opts.Connect(name)
		if err != nil {
			log.Warnf("Cannot connect to the %s database: %s", name, err)
			if err := dir.WriteRows(samples.FileName("connect", name), &samples.Rows{Error: err.Error()}); err != nil {
				return nil, err
			}
			continue
		}
		_, err = runSources(conn, dir, sources, name)
		conn.Close()
		if err != nil {
			return nil, err
		}
		done = append(done, name)
	}
	return done, nil
}

func reportedPort(got map[string]*samples.Rows, opts Options) string {
	if p, ok := setting(got["settings"], "port"); ok {
		return p
	}
	if p := got["server"].Get(0, "server_port"); p != nil {
		return *p
	}
	if opts.Port != 0 {
		return strconv.Itoa(opts.Port)
	}
	return ""
}

func setting(r *samples.Rows, name string) (string, bool) {
	if r == nil {
		return "", false
	}
	for i := range r.Rows {
		if v := r.Get(i, "name"); v != nil && *v == name {
			if p := r.Get(i, "value"); p != nil {
				return *p, true
			}
		}
	}
	return "", false
}

func serverInfo(got map[string]*samples.Rows, port string) ServerInfo {
	srv := ServerInfo{}
	srv.Port, _ = strconv.Atoi(port)
	srv.DataDir, _ = setting(got["settings"], "data_directory")
	if v, ok := setting(got["settings"], "unix_socket_directories"); ok {
		for _, d := range strings.Split(v, ",") {
			d = strings.Trim(strings.TrimSpace(d), `"`)
			if filepath.IsAbs(d) {
				srv.SocketDirs = append(srv.SocketDirs, d)
			}
		}
	}
	if a := got["server"].Get(0, "server_addr"); a != nil {
		srv.Addr = *a
	}
	return srv
}

func sameFile(a, b string) bool {
	fa, err := os.Stat(a)
	if err != nil {
		return false
	}
	fb, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(fa, fb)
}
