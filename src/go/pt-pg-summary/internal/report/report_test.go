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

package report

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/collect"
	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/samples"
)

func sampleDir(t *testing.T, files map[string]string) *samples.Dir {
	t.Helper()
	path := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(path, samples.Internal), nil, 0o600))
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(path, name), []byte(content), 0o600))
	}
	dir, err := samples.Open(path)
	require.NoError(t, err)
	return dir
}

func render(t *testing.T, files map[string]string) string {
	t.Helper()
	var out strings.Builder
	require.NoError(t, Render(&out, sampleDir(t, files)))
	return out.String()
}

func readFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	require.NoError(t, err)
	return string(b)
}

func primary(t *testing.T) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, part := range strings.Split("\n"+readFile(t, "testdata/primary.samples"), "\n-- ")[1:] {
		name, content, _ := strings.Cut(part, " --\n")
		files[name] = content + "\n"
	}
	return files
}

func TestRender(t *testing.T) {
	_, example, _ := strings.Cut(readFile(t, "../../README.rst"), ".. code-block:: none\n\n")
	example, _, _ = strings.Cut(example, "\nSections\n")
	want := strings.ReplaceAll("\n"+example, "\n    ", "\n")[1:]
	if diff := cmp.Diff(want, render(t, primary(t))); diff != "" {
		t.Errorf("the report differs from the example in the README (-want +got):\n%s", diff)
	}
}

func TestRenderWithoutData(t *testing.T) {
	const failure = `{"error":"pq: storniere Anfrage wegen Zeitüberschreitung einer Sperre (55P03)"}`
	const reason = "a table is locked by another session"
	failed, oneFailed := map[string]string{samples.Internal: "locality local\n", "patroni": "error: " + reason, "config-files": "error: " + reason}, primary(t)
	for _, name := range []string{"stat-database-1", "stat-database-2"} {
		failed[name] = failure
	}
	for _, s := range collect.Global {
		failed[s.Name] = failure
	}
	for _, s := range collect.PerDatabase {
		failed[samples.FileName(s.Name, "orders")], oneFailed[samples.FileName(s.Name, "orders")] = failure, failure
	}
	for name, test := range map[string]struct {
		files   map[string]string
		reasons []string
	}{
		"nothing collected":   {map[string]string{samples.Internal: ""}, []string{"not collected", "cannot tell whether the server is local"}},
		"every source failed": {failed, []string{reason, "(not collected)"}},
	} {
	lines:
		for _, line := range strings.Split(strings.TrimSpace(render(t, test.files)), "\n") {
			if strings.HasPrefix(line, "# ") || line == "None detected" {
				continue
			}
			for _, r := range test.reasons {
				if strings.Contains(line, r) {
					continue lines
				}
			}
			t.Errorf("%s: %q gives no reason", name, line)
		}
	}

	report := render(t, oneFailed)
	for _, title := range []string{"Extensions", "Noteworthy Technologies", "Key Features", "Encryption", "Vacuum", "Top 10 biggest tables", "TOAST"} {
		_, body, _ := strings.Cut(report, "# "+title+" #")
		body, _, _ = strings.Cut(body, "\n# ")
		if !strings.Contains(body, "orders") || !strings.Contains(body, reason) {
			t.Errorf("%s does not say why orders is missing:\n%s", title, body)
		}
	}
}

func TestSections(t *testing.T) {
	standby := func(addr, receiver string) map[string]string {
		return map[string]string{
			samples.Internal: "port 5433\nvia_socket false\nconnect_host db2.example.com\nconnect_port 6432\nhostname laptop\nlocality remote\n",
			"server": `{"columns":["version","server_version_num","postmaster_start_time","now","is_in_recovery","server_addr","server_port","current_user"],
"rows":[["PostgreSQL 14.24 (Ubuntu 14.24-1.pgdg22.04+1) on x86_64-pc-linux-gnu, compiled by gcc (Ubuntu 11.4.0-1ubuntu1~22.04) 11.4.0, 64-bit","140024","2026-12-08 22:20:09.25+05:30","2026-12-08 22:21:14.5+05:30","true",` + addr + `,"5433","report"]]}`,
			"settings":     `{"columns":["name","setting","source","value"],"rows":[["TimeZone","Asia/Kolkata","configuration file","Asia/Kolkata"]]}`,
			"databases":    `{"columns":["datname"],"rows":[["app"]]}`,
			"activity":     `{"columns":["state","backend_type"],"rows":[["idle","client backend"],[null,null]]}`,
			"replication":  `{"columns":["application_name"]}`,
			"wal-receiver": `{"columns":["status","sender_host","sender_port"],"rows":[` + receiver + `]}`,
		}
	}
	const standbyReport = `# Report On Port 5433 ########################################
                     User | report (%s)
                     Time | 2026-12-08 22:21:14 (Asia/Kolkata)
                 Hostname | %s
                  Version | PostgreSQL 14.24
                 Built On | x86_64-pc-linux-gnu, gcc (Ubuntu 11.4.0-1ubuntu1~22.04) 11.4.0
                  Started | 2026-12-08 22:20 (up 0+00:01:05)
                Databases | 1
                  Datadir | (not readable: needs pg_monitor or superuser)
                Processes | 1 connected, 0 active (other sessions not readable: needs pg_monitor or superuser)
              Replication | Is a replica %s, has 0 replicas connected
`
	const (
		timeout        = `{"error":"pq: storniere Anfrage wegen Zeitüberschreitung der Anfrage (57014)"}`
		counters       = `{"columns":["datname","numbackends","xact_commit","tup_returned","sampled_at"],"rows":[`
		pgTDE          = `{"columns":["extname","extversion"],"rows":[["pg_tde","2.1"]]}`
		nodes          = `{"columns":["node_id","node_name","type","upstream_node_id","active"],"rows":[["1","pg-a","primary",null,"true"],["2","pg-b","standby","1","false"]]}`
		countersFailed = "# Counters diff after 10 seconds #############################\n(not readable: query took longer than 60 s or was cancelled)\n"
		repmgrd        = `{"columns":["pid","ppid","cmdline"],"rows":[["7","1","/usr/bin/repmgrd -f /etc/repmgr.conf"]]}`
		databases      = `{"columns":["datname","datistemplate"],"rows":[["app","false"],["ops","false"],["template1","true"]]}`
		empty          = `{"columns":["extname","extversion"]}`
		denied         = `{"error":"pq: permission denied for database \"ops\" (42501)"}`
		opsClosed      = "ops: not connected: needs CONNECT on the database\n"
	)
	for _, test := range []struct {
		name    string
		section func(*Context) string
		files   map[string]string
		want    string
	}{
		{"standby without a WAL receiver", reportOnPort, standby(`"172.22.0.3"`, ``),
			fmt.Sprintf(standbyReport, "172.22.0.3:5433", "db2.example.com (172.22.0.3)", "(WAL receiver not running)")},
		{"standby with a hidden upstream", reportOnPort, standby(`"172.22.0.3"`, `[null,null,null]`),
			fmt.Sprintf(standbyReport, "172.22.0.3:5433", "db2.example.com (172.22.0.3)", "(upstream not readable: needs pg_monitor or superuser)")},
		{"standby behind a pooler", reportOnPort, standby(`null`, `["streaming","2001:db8::1","5432"]`),
			fmt.Sprintf(standbyReport, "db2.example.com:6432", "db2.example.com", "of [2001:db8::1]:5432 (streaming)")},

		{"counters reset between the snapshots", countersDiff, map[string]string{
			"stat-database-1": counters + `["app","3","5000","171000000","100.0"]]}`,
			"stat-database-2": counters + `["app","3","12","340","110.2"]]}`,
		}, "# Counters diff after 10 seconds #############################\napp: statistics were reset between the snapshots\n"},
		{"idle server and a new database", countersDiff, map[string]string{
			"stat-database-1": counters + `["app","3","5000","171000000","100.0"]]}`,
			"stat-database-2": counters + `["app","4","5000","171000000","101.0"],["new","1","99","99","101.0"]]}`,
		}, "# Counters diff after 1 second ###############################\n(no activity)\n"},
		{"first snapshot of the counters failed", countersDiff, map[string]string{samples.Internal: "sleep 10\n", "stat-database-1": timeout, "stat-database-2": counters + `["app","3","12","340","110.2"]]}`}, countersFailed},
		{"second snapshot of the counters failed", countersDiff, map[string]string{samples.Internal: "sleep 10\n", "stat-database-1": counters + `["app","3","12","340","110.2"]]}`, "stat-database-2": timeout}, countersFailed},

		{"no LISTEN seen", noteworthyTechnologies, map[string]string{"notify": `{"columns":["queue_usage","listeners","can_see_queries"],"rows":[["0","0","true"]]}`},
			Section("Noteworthy Technologies") + `    Prepared transactions | (not collected)
         Temporary tables | (not collected)
            LISTEN/NOTIFY | Not seen (only the last query of each session is checked)
       Partitioned tables | (not collected)
           Foreign tables | (not collected)
             Publications | (not collected)
            Subscriptions | (not collected)
`},
		{"executable of another user", postgresExecutable, map[string]string{samples.Internal: "locality local\n", "executable": "error: permission denied\n"},
			Section("PostgreSQL Executable") + "(not readable: permission denied)\n"},
		{"tablespace without its directory", tablespaces, map[string]string{"tablespaces": `{"columns":["spcname","owner","location","size_readable","size_bytes"],"rows":[["ts1","postgres","/mnt/ts1","true",null]]}`},
			Section("Tablespaces") + ` Name  Owner     Location  Size
 ====  ========  ========  ====
 ts1   postgres  /mnt/ts1     -
ts1: not readable: cannot open the directory
`},
		{"no extensions and a closed database", extensions, map[string]string{"extensions@app": empty, "connect@ops": denied},
			Section("Extensions") + "(no extensions besides plpgsql)\n" + opsClosed},
		{"no tables and a closed database", topTables, map[string]string{"top-tables@app": empty, "connect@ops": denied},
			Section("Top 10 biggest tables") + "(no user tables)\n" + opsClosed},
		{"no TOAST and a closed database", toast, map[string]string{"toast@app": empty, "connect@ops": denied},
			Section("TOAST") + "(no TOAST data)\n" + opsClosed},
		{"pg_tde not installed", encryption, map[string]string{"settings": `{"columns":["name","value"],"rows":[["shared_preload_libraries",""]]}`, "extensions@app": empty, "connect@ops": denied},
			Section("Encryption") + "pg_tde not installed\n" + opsClosed},

		{"no HA on a remote server", highAvailability, map[string]string{samples.Internal: "locality remote\n", "databases": databases, "extensions@app": empty},
			Section("HA") + "None detected\n                   repmgr | (not collected in some databases)\n                  Patroni | (server is not local)\n"},
		{"no HA found and hidden processes", highAvailability, map[string]string{samples.Internal: "locality local\n", "processes": `{"error":"cannot see the processes of other users"}`, "databases": databases, "extensions@app": empty, "extensions@ops": empty},
			Section("HA") + "None detected\n                  Patroni | (not readable: cannot see the processes of other users)\n"},
		{"Patroni does not answer", highAvailability, map[string]string{"patroni": "error: connection refused\n"},
			Section("HA") + "                  Patroni | (connection refused)\n"},
		{"repmgr on a remote server", highAvailability, map[string]string{samples.Internal: "locality remote\n", "repmgr@repmgr": nodes}, Section("HA") + `                   repmgr | 2 nodes, repmgrd unknown (server is not local)
 Node  Type     Upstream  Active
 ====  =======  ========  ======
 pg-a  primary  -         true
 pg-b  standby  pg-a      false
`},
		{"repmgr hidden from the role", highAvailability, map[string]string{"repmgr@repmgr": `{"error":"pq: permission denied for schema repmgr (42501)"}`},
			Section("HA") + "                   repmgr | (not readable: needs superuser, or USAGE on schema repmgr and SELECT on repmgr.nodes)\n"},
		{"repmgr database not in the report", highAvailability, map[string]string{samples.Internal: "locality local\n", "processes": repmgrd, "databases": databases, "extensions@app": empty},
			Section("HA") + "                   repmgr | repmgrd running (its database is not in the report)\n"},
		{"repmgrd of another server", highAvailability, map[string]string{samples.Internal: "locality local\n", "processes": repmgrd, "databases": databases, "extensions@app": empty, "extensions@ops": empty},
			Section("HA") + "None detected\n"},

		{"pg_tde with a hidden preload setting and one failed query", encryption, map[string]string{
			"settings":       `{"columns":["name","value"]}`,
			"extensions@app": pgTDE, "tde@app": timeout,
			"extensions@old": pgTDE, "tde@old": `{"columns":["encrypted_relations"],"rows":[["3"]]}`,
		}, Section("Encryption") + `           pg_tde preload | (not readable: needs pg_monitor or superuser)
 Database  pg_tde                                           Encrypted relations
 ========  ======  ============================================================
 app       2.1     (not readable: query took longer than 60 s or was cancelled)
 old       2.1                                                                3
`},

		{"configuration files need EXECUTE", configurationFile, map[string]string{samples.Internal: "locality remote\n", "config-files": "error: pq: permission denied for function pg_stat_file (42501)\n"},
			Section("Configuration File") + "(not readable: needs superuser, or EXECUTE on pg_read_file, pg_stat_file and pg_ls_dir and, outside the data directory, pg_read_server_files)\n"},
		{"some configuration files not readable", configurationFile, map[string]string{
			"config-files": samples.ConfigHeader("/etc/pg/main.conf", "") + "port = 5433 # moved\n" +
				samples.ConfigHeader("/etc/pg/secret.conf", "permission denied; pq: absolute path not allowed (42501)") +
				samples.ConfigHeader("/etc/pg/root.conf", `pq: could not open file "/etc/pg/root.conf" for reading: Permission denied (42501)`) +
				samples.ConfigHeader("/etc/pg/gone.conf", "no such file or directory"),
		}, Section("Configuration File") + `              Config File | /etc/pg/main.conf
port = 5433
              Config File | /etc/pg/secret.conf (not readable: needs superuser, or EXECUTE on pg_read_file, pg_stat_file and pg_ls_dir and, outside the data directory, pg_read_server_files)
              Config File | /etc/pg/root.conf (not readable: could not open file "/etc/pg/root.conf" for reading: Permission denied (42501))
              Config File | /etc/pg/gone.conf (not readable: no such file or directory)
`},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := &Context{dir: sampleDir(t, test.files), rows: map[string]loaded{}}
			if diff := cmp.Diff(test.want, test.section(c)); diff != "" {
				t.Errorf("section differs (-want +got):\n%s", diff)
			}
		})
	}
}
