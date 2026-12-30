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

package main

import (
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/alecthomas/kong"
	"github.com/lib/pq"
	"github.com/sirupsen/logrus"

	"github.com/percona/percona-toolkit/src/go/lib/config"
	"github.com/percona/percona-toolkit/src/go/lib/pginfo"
	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/tu"
)

type Test struct {
	name     string
	host     string
	port     string
	username string
	password string
}

func (test Test) dsn(dbName string) string {
	return strings.Join([]string{
		connPart("host", test.host), connPart("port", test.port), connPart("user", test.username),
		connPart("password", test.password), "sslmode=disable", connPart("dbname", dbName),
	}, " ")
}

var tests []Test = []Test{
	{"source", tu.IPv4Host, tu.SourcePort, tu.Username, tu.Password},
	{"replica", tu.IPv4Host, tu.ReplicaPort, tu.Username, tu.Password},
	{"source_socket", tu.SocketDir, tu.SourcePort, tu.Username, tu.Password},
}

var logger = logrus.New()

const testSleep = 1

var sandboxAvailable bool

func TestMain(m *testing.M) {
	logger.SetLevel(logrus.WarnLevel)
	if db, err := connect(tests[0].dsn("postgres")); err == nil {
		sandboxAvailable = true
		db.Close()
	}
	code := m.Run()
	os.Exit(code)
}

func skipIfNoSandbox(t *testing.T) {
	if sandboxAvailable {
		return
	}
	if os.Getenv("PT_PG_SANDBOX_REQUIRED") != "" {
		t.Fatalf("no sandbox on %s:%s and PT_PG_SANDBOX_REQUIRED is set", tu.IPv4Host, tu.SourcePort)
	}
	t.Skipf("no sandbox on %s:%s, run sandbox-pg/test-env start", tu.IPv4Host, tu.SourcePort)
}

func skipIfNoSocket(t *testing.T, test Test) {
	if test.host != "" {
		return
	}
	if os.Getenv("PT_PG_SANDBOX_REQUIRED") != "" {
		t.Fatal("no PG_SOCKET_DIR and PT_PG_SANDBOX_REQUIRED is set")
	}
	t.Skip("no unix_socket_directories on this server")
}

func connectTo(t *testing.T, test Test, dbName string) *sql.DB {
	db, err := connect(test.dsn(dbName))
	if err != nil {
		t.Fatalf("Cannot connect to the db using %q: %s", test.dsn(dbName), err)
	}
	return db
}

func TestConnection(t *testing.T) {
	skipIfNoSandbox(t)
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			skipIfNoSocket(t, test)
			db := connectTo(t, test, "postgres")
			db.Close()
		})
	}
}

func TestConnectionSpecialCharacters(t *testing.T) {
	skipIfNoSandbox(t)

	const user, password = `pt user's \ name`, `pass word's \ end`

	admin := connectTo(t, tests[0], "postgres")
	defer admin.Close()
	dropRole := "DROP ROLE IF EXISTS " + pq.QuoteIdentifier(user)
	for _, query := range []string{
		dropRole,
		fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD %s", pq.QuoteIdentifier(user), pq.QuoteLiteral(password)),
	} {
		if _, err := admin.Exec(query); err != nil {
			t.Fatalf("%s: %s", query, err)
		}
	}
	defer admin.Exec(dropRole) //nolint:errcheck

	test := tests[0]
	test.username, test.password = user, password
	connectTo(t, test, "postgres").Close()

	port, err := strconv.Atoi(test.port)
	if err != nil {
		t.Fatal(err)
	}
	dsn := buildConnString(connOpts{
		Host: test.host, Port: port, User: user, Password: config.StdinRequestString(password), DisableSSL: true,
	}, "postgres")
	db, err := connect(dsn)
	if err != nil {
		t.Fatalf("Cannot connect using %q: %s", dsn, err)
	}
	db.Close()
}

func TestSSLConnection(t *testing.T) {
	skipIfNoSandbox(t)
	if tu.SSLDir == "" {
		t.Skip("PostgreSQL is built without SSL")
	}

	port, err := strconv.Atoi(tu.SourcePort)
	if err != nil {
		t.Fatal(err)
	}
	dsn := buildConnString(connOpts{
		Host: tu.IPv4Host, Port: port, User: tu.Username, Password: config.StdinRequestString(tu.Password),
	}, "postgres")
	verifyFull := dsn + " sslmode=verify-full " + connPart("sslrootcert", tu.SSLDir+"/ca.crt")
	clientCert := verifyFull + " " + connPart("sslcert", tu.SSLDir+"/client.crt") + " " + connPart("sslkey", tu.SSLDir+"/client.key")

	for _, test := range []struct {
		name       string
		dsn        string
		clientCert bool
	}{
		{"no_disable_ssl", dsn, false},
		{"verify_full", verifyFull, false},
		{"client_certificate", clientCert, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			db, err := connect(test.dsn)
			if err != nil {
				t.Fatalf("Cannot connect using %q: %s", test.dsn, err)
			}
			defer db.Close()

			var ssl bool
			var clientDN sql.NullString
			if err := db.QueryRow("SELECT ssl, client_dn FROM pg_stat_ssl WHERE pid = pg_backend_pid()").Scan(&ssl, &clientDN); err != nil {
				t.Fatalf("pg_stat_ssl: %s", err)
			}
			if !ssl || (clientDN.String != "") != test.clientCert {
				t.Errorf("ssl = %v, client_dn = %q, want true and a client certificate: %v", ssl, clientDN.String, test.clientCert)
			}
		})
	}
}

func TestNewWithLogger(t *testing.T) {
	skipIfNoSandbox(t)
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			skipIfNoSocket(t, test)
			db := connectTo(t, test, "postgres")
			defer db.Close()
			if _, err := pginfo.NewWithLogger(db, nil, testSleep, logger); err != nil {
				t.Errorf("Cannot run NewWithLogger using %q: %s", test.dsn("postgres"), err)
			}
		})
	}
}

func TestCollectGlobalInfo(t *testing.T) {
	skipIfNoSandbox(t)
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			skipIfNoSocket(t, test)
			db := connectTo(t, test, "postgres")
			defer db.Close()
			info, err := pginfo.NewWithLogger(db, nil, testSleep, logger)
			if err != nil {
				t.Fatalf("Cannot run NewWithLogger using %q: %s", test.dsn("postgres"), err)
			}
			errs := info.CollectGlobalInfo(db)
			if len(errs) > 0 {
				for _, err := range errs {
					t.Logf("collect error: %s", err)
				}
				t.Fatalf("Cannot collect global information using %q", test.dsn("postgres"))
			}

			var serverVersion string
			if err := db.QueryRow("SHOW server_version").Scan(&serverVersion); err != nil {
				t.Fatalf("SHOW server_version: %s", err)
			}
			major := fmt.Sprintf("%d", info.ServerVersion.Segments()[0])
			if !strings.HasPrefix(serverVersion, major) {
				t.Errorf("ServerVersion = %s, the server reports %s", info.ServerVersion, serverVersion)
			}

			if len(info.ClusterInfo) != 1 {
				t.Fatalf("ClusterInfo has %d rows, want 1", len(info.ClusterInfo))
			}
			cluster := info.ClusterInfo[0]
			if cluster.Usename != test.username {
				t.Errorf("ClusterInfo.Usename = %q, want %q", cluster.Usename, test.username)
			}
			if standby := test.port == tu.ReplicaPort; cluster.IsReplica != standby {
				t.Errorf("ClusterInfo.IsReplica = %v, want %v", cluster.IsReplica, standby)
			}

			activeClient := false
			for _, client := range info.ConnectedClients {
				if string(client.Usename) == test.username && client.State.String == "active" {
					activeClient = true
				}
			}
			if !activeClient {
				t.Errorf("ConnectedClients has no active %s session", test.username)
			}

			portSetting := ""
			for _, setting := range info.Settings {
				if setting.Name == "port" {
					portSetting = setting.Setting
				}
			}
			if portSetting != test.port {
				t.Errorf("Settings port = %q, want %q", portSetting, test.port)
			}
		})
	}
}

func TestCollectPerDatabaseInfo(t *testing.T) {
	skipIfNoSandbox(t)
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			skipIfNoSocket(t, test)
			db := connectTo(t, test, "postgres")
			defer db.Close()
			info, err := pginfo.NewWithLogger(db, nil, testSleep, logger)
			if err != nil {
				t.Fatalf("Cannot run New using %q: %s", test.dsn("postgres"), err)
			}
			names := info.DatabaseNames()
			for _, want := range []string{"pagila", "pt_test"} {
				found := false
				for _, name := range names {
					if name == want {
						found = true
					}
				}
				if !found {
					t.Fatalf("database %s is not in %v", want, names)
				}
			}

			pagila := connectTo(t, test, "pagila")
			defer pagila.Close()
			tx, err := pagila.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
			if err != nil {
				t.Fatalf("Cannot begin a transaction in pagila: %s", err)
			}
			defer tx.Rollback()
			if _, err := tx.Exec("LOCK TABLE film IN ACCESS SHARE MODE"); err != nil {
				t.Fatalf("Cannot lock pagila.film: %s", err)
			}

			for _, dbName := range names {
				conn := connectTo(t, test, dbName)
				if err := info.CollectPerDatabaseInfo(conn, dbName); err != nil {
					t.Errorf("Cannot collect information for the %s database using %q: %s",
						dbName, test.dsn(dbName), err)
				}
				conn.Close()
			}

			filmLocked := false
			for _, access := range info.TableAccess["pagila"] {
				if access.Relname == "film" && access.Datname.String == "pagila" {
					filmLocked = true
				}
			}
			if !filmLocked {
				t.Errorf("TableAccess for pagila does not show the lock held on film")
			}

			for _, dbName := range names {
				table := info.TableCacheHitRatio[dbName]
				if table == nil || !table.Ratio.Valid || table.Ratio.Float64 < 0 || table.Ratio.Float64 > 1 {
					t.Errorf("TableCacheHitRatio for %s = %+v, want a ratio in [0, 1]", dbName, table)
				}
				index := info.IndexCacheHitRatio[dbName]
				if index == nil || !index.Ratio.Valid || index.Ratio.Float64 < 0 || index.Ratio.Float64 > 1 {
					t.Errorf("IndexCacheHitRatio for %s = %+v, want a ratio in [0, 1]", dbName, index)
				}
			}
		})
	}
}

func TestReplicationTopology(t *testing.T) {
	skipIfNoSandbox(t)

	source := connectTo(t, tests[0], "postgres")
	defer source.Close()

	var inRecovery bool
	if err := source.QueryRow("SELECT pg_is_in_recovery()").Scan(&inRecovery); err != nil {
		t.Fatalf("pg_is_in_recovery on %s: %s", tests[0].name, err)
	}
	if inRecovery {
		t.Errorf("%s is in recovery, expected the primary", tests[0].name)
	}

	info, err := pginfo.NewWithLogger(source, nil, testSleep, logger)
	if err != nil {
		t.Fatalf("Cannot run NewWithLogger using %q: %s", tests[0].dsn("postgres"), err)
	}
	if errs := info.CollectGlobalInfo(source); len(errs) > 0 {
		for _, err := range errs {
			t.Logf("collect error: %s", err)
		}
		t.Fatalf("Cannot collect global information using %q", tests[0].dsn("postgres"))
	}
	if len(info.ReplicaHosts10) != 1 {
		t.Fatalf("%s has %d standbys, want 1", tests[0].name, len(info.ReplicaHosts10))
	}
	standby := info.ReplicaHosts10[0]
	if standby.State.String != "streaming" || standby.ClientAddr.String != tu.IPv4Host {
		t.Errorf("standby on %s: state %q from %q, want \"streaming\" from %q",
			tests[0].name, standby.State.String, standby.ClientAddr.String, tu.IPv4Host)
	}
	if !standby.ByteLag.Valid || standby.ByteLag.Float64 < 0 {
		t.Errorf("standby on %s: byte lag %+v, want a non-negative number", tests[0].name, standby.ByteLag)
	}

	replica := connectTo(t, tests[1], "postgres")
	defer replica.Close()

	if err := replica.QueryRow("SELECT pg_is_in_recovery()").Scan(&inRecovery); err != nil {
		t.Fatalf("pg_is_in_recovery on %s: %s", tests[1].name, err)
	}
	if !inRecovery {
		t.Errorf("%s is not in recovery, expected the standby", tests[1].name)
	}

	replicaInfo, err := pginfo.NewWithLogger(replica, nil, testSleep, logger)
	if err != nil {
		t.Fatalf("Cannot run NewWithLogger using %q: %s", tests[1].dsn("postgres"), err)
	}
	if errs := replicaInfo.CollectGlobalInfo(replica); len(errs) > 0 {
		for _, err := range errs {
			t.Logf("collect error: %s", err)
		}
		t.Fatalf("Cannot collect global information using %q", tests[1].dsn("postgres"))
	}
	if len(replicaInfo.ReplicaHosts10) != 0 {
		t.Errorf("%s reports %d standbys of its own, want none", tests[1].name, len(replicaInfo.ReplicaHosts10))
	}
}

func TestParseFlags(t *testing.T) {
	oldArgs := os.Args
	t.Cleanup(func() { os.Args = oldArgs })
	os.Args = []string{toolname, "--no-version-check", "-h", "db.example.com", "-U", "bob", "--no-disable-ssl"}

	var opts cliOptions
	if _, _, err := config.Setup(toolname, &opts, kong.PostBuild(noShortHelp)); err != nil {
		t.Fatal(err)
	}
	if opts.Host != "db.example.com" || opts.User != "bob" || opts.DisableSSL {
		t.Errorf("got host %q user %q disable-ssl %v", opts.Host, opts.User, opts.DisableSSL)
	}
}

const semVerRE = `(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)` +
	`(?:-(?:(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*)(?:\.(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*))*))?` +
	`(?:\+(?:[0-9a-zA-Z-]+(?:\.[0-9a-zA-Z-]+)*))?`

func TestVersionOption(t *testing.T) {
	out, err := exec.Command("../../../bin/"+toolname, "--version").Output()
	if err != nil {
		t.Errorf("error executing %s --version: %s", toolname, err.Error())
	}
	re := regexp.MustCompile(toolname + `\n.*Version v?` + semVerRE + `\n`)
	if !re.Match(out) {
		t.Errorf("%s --version returns wrong result:\n%s", toolname, out)
	}
}
