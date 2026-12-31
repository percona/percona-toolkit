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
	"bytes"
	"database/sql"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/alecthomas/kong"
	"github.com/lib/pq"
	log "github.com/sirupsen/logrus"
	"golang.org/x/term"

	"github.com/percona/percona-toolkit/src/go/lib/config"
	"github.com/percona/percona-toolkit/src/go/lib/versioncheck"
	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/collect"
	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/report"
	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/samples"
)

const (
	toolname       = "pt-pg-summary"
	connectTimeout = 10 * time.Second
	readTimeout    = 65 * time.Second
)

// We do not set anything here, these variables are defined by the Makefile
var (
	Build     string //nolint
	GoVersion string //nolint
	Version   string //nolint
	Commit    string //nolint
)

type connOpts struct {
	Host       string                    `name:"host" short:"h" help:"Host to connect to"`
	Port       int                       `name:"port" short:"p" help:"Port number to use for connection"`
	User       string                    `name:"username" short:"U" help:"User for login if not current user"`
	Password   config.StdinRequestString `name:"password" placeholder:"PASSWORD" short:"W" help:"Password to use when connecting. Omit the value to be prompted"`
	DisableSSL bool                      `name:"disable-ssl" help:"Disable SSL for the connection" default:"true" negatable:""`
}

type cliOptions struct {
	config.ConfigFlag
	connOpts
	AskPass             bool     `name:"ask-pass" hidden:"" help:"Prompt for a password when connecting to PostgreSQL"`
	ReadSamples         string   `name:"read-samples" help:"Create a report from the files found in this directory"`
	SaveSamples         string   `name:"save-samples" help:"Save the data files used to generate the summary in this directory"`
	Databases           []string `name:"databases" help:"Summarize this comma-separated list of databases. All if not specified"`
	Seconds             int      `name:"sleep" help:"Seconds to sleep when gathering status counters" default:"10"`
	DefaultsFile        string   `name:"defaults-file" hidden:"" help:"Only read PostgreSQL options from the given file"`
	ListEncryptedTables bool     `name:"list-encrypted-tables" hidden:"" help:"Include a list of the encrypted tables in all databases"`
	LogLevel            string   `name:"log-level" short:"l" help:"Log level: ${enum}" enum:"panic,fatal,error,warn,info,debug" default:"warn"`
	Verbose             bool     `name:"verbose" help:"Show verbose log"`
	Debug               bool     `name:"debug" help:"Show debug information in the logs"`
	config.VersionFlag
	config.VersionCheckFlag
}

func (c *cliOptions) AfterApply() error {
	if c.AskPass && c.Password == "" {
		c.Password = config.ASK_PLACEHOLDER
	}
	err := c.connOpts.Password.Request(func() (string, error) {
		print("Password: ")
		pass, err := term.ReadPassword(0)
		return string(pass), err
	})
	if err != nil {
		log.Errorf("Cannot read the password: %s", err)
		os.Exit(1)
	}

	log.SetLevel(c.logLevel())

	if c.VersionCheck {
		advice, err := versioncheck.CheckUpdates(toolname, Version)
		if err != nil {
			log.Errorf("cannot check version updates: %s", err.Error())
		} else if advice != "" {
			log.Warnf("%s", advice)
		}
	}

	return nil
}

func (c *cliOptions) logLevel() log.Level {
	switch {
	case c.Debug:
		return log.DebugLevel
	case c.Verbose:
		return log.InfoLevel
	}
	level, err := log.ParseLevel(c.LogLevel)
	if err != nil {
		return log.WarnLevel
	}
	return level
}

func noShortHelp(k *kong.Kong) error {
	k.Model.HelpFlag.Short = 0
	return nil
}

func main() {
	var opts cliOptions
	_, _, err := config.Setup(
		toolname,
		&opts,
		kong.UsageOnError(),
		kong.PostBuild(noShortHelp),
		kong.Vars{
			"version": fmt.Sprintf(
				"%s\nVersion %s\nBuild: %s using %s\nCommit: %s",
				toolname, Version, Build, GoVersion, Commit,
			),
		},
	)
	if err != nil {
		log.Errorf("cannot get parameters: %s", err.Error())
		os.Exit(1)
	}

	if opts.ReadSamples != "" {
		os.Exit(readSamples(opts.ReadSamples))
	}
	os.Exit(summarize(opts))
}

func readSamples(path string) int {
	dir, err := samples.Open(path)
	if err != nil {
		log.Errorf("Cannot read the samples: %s", err)
		return 1
	}
	if err := report.Render(os.Stdout, dir); err != nil {
		log.Errorf("Cannot write the report: %s", err)
		return 1
	}
	return 0
}

func summarize(opts cliOptions) int {
	var dir *samples.Dir
	var err error
	if opts.SaveSamples != "" {
		dir, err = samples.Create(opts.SaveSamples)
	} else {
		dir, err = samples.CreateTemp()
	}
	if err != nil {
		log.Error(err)
		return 1
	}
	var rendering sync.Mutex
	if opts.SaveSamples == "" {
		defer dir.Remove()
		stop := make(chan os.Signal, 1)
		signal.Ignore(syscall.SIGPIPE)
		signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
		if !signal.Ignored(syscall.SIGHUP) {
			signal.Notify(stop, syscall.SIGHUP)
		}
		go func() {
			<-stop
			rendering.Lock()
			dir.Remove()
			os.Exit(1)
		}()
	}

	log.Infof("Connecting to the database server using: %s", safeConnString(opts.connOpts, "postgres"))
	dsn := buildConnString(opts.connOpts, "postgres")
	db, err := connect(dsn)
	if err != nil {
		log.Errorf("Cannot connect to the database: %s", err)
		return 1
	}
	defer db.Close()
	log.Infof("Connection OK")

	server, err := pq.NewConfig(dsn)
	if err != nil {
		log.Errorf("Cannot parse the connection parameters: %s", err)
		return 1
	}

	hosts := []string{connectHost(server.Host, server.Hostaddr)}
	for _, m := range server.Multi {
		hosts = append(hosts, connectHost(m.Host, m.Hostaddr))
	}

	err = collect.Run(db, dir, collect.Options{
		Databases:   opts.Databases,
		Sleep:       opts.Seconds,
		Host:        strings.Join(hosts, ","),
		Port:        int(server.Port),
		ToolVersion: Version,
		Connect: func(dbname string) (*sql.DB, error) {
			return connect(buildConnString(opts.connOpts, dbname))
		},
	})
	if err != nil {
		log.Errorf("Cannot collect the samples: %s", err)
		return 1
	}

	var out bytes.Buffer
	rendering.Lock()
	err = report.Render(&out, dir)
	rendering.Unlock()
	if err == nil {
		_, err = out.WriteTo(os.Stdout)
	}
	if err != nil {
		log.Errorf("Cannot write the report: %s", err)
		return 1
	}
	return 0
}

func connectHost(host string, addr netip.Addr) string {
	if addr.IsValid() && (host == "" || host == "localhost") {
		return addr.String()
	}
	return host
}

type limitedConn struct {
	net.Conn
	limit time.Duration
}

func (c limitedConn) Read(b []byte) (int, error) {
	timer := time.AfterFunc(c.limit, func() { _ = c.SetReadDeadline(time.Now()) })
	defer timer.Stop()
	return c.Conn.Read(b)
}

type limitedDialer struct{}

func (d limitedDialer) Dial(network, address string) (net.Conn, error) {
	return d.DialTimeout(network, address, 0)
}

func (limitedDialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	conn, err := net.DialTimeout(network, address, timeout)
	if err != nil {
		return nil, err
	}
	return limitedConn{conn, readTimeout}, nil
}

func connect(dsn string) (*sql.DB, error) {
	cfg, err := pq.NewConfig(dsn)
	if err != nil {
		return nil, err
	}
	if cfg.ConnectTimeout == 0 && os.Getenv("PGCONNECT_TIMEOUT") == "" {
		cfg.ConnectTimeout = connectTimeout
	}
	connector, err := pq.NewConnectorConfig(cfg)
	if err != nil {
		return nil, err
	}
	connector.Dialer(limitedDialer{})
	db := sql.OpenDB(connector)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func connPart(key, value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `'`, `\'`)
	return key + "='" + value + "'"
}

func buildConnString(opts connOpts, dbName string) string {
	parts := []string{}
	if opts.Host != "" {
		parts = append(parts, connPart("host", opts.Host))
	}
	if opts.Port != 0 {
		parts = append(parts, fmt.Sprintf("port=%d", opts.Port))
	}
	if opts.User != "" {
		parts = append(parts, connPart("user", opts.User))
	}
	if opts.Password != "" {
		parts = append(parts, connPart("password", string(opts.Password)))
	}
	if opts.DisableSSL {
		parts = append(parts, "sslmode=disable")
	}
	if dbName == "" {
		dbName = "postgres"
	}
	parts = append(parts, connPart("dbname", dbName))

	return strings.Join(parts, " ")
}

// build the same connection string as buildConnString but the password is hidden so
// we can display this in the logs
func safeConnString(opts connOpts, dbName string) string {
	parts := []string{}
	if opts.Host != "" {
		parts = append(parts, connPart("host", opts.Host))
	}
	if opts.Port != 0 {
		parts = append(parts, fmt.Sprintf("port=%d", opts.Port))
	}
	if opts.User != "" {
		parts = append(parts, connPart("user", opts.User))
	}
	if opts.Password != "" {
		parts = append(parts, "password=******")
	}
	if opts.DisableSSL {
		parts = append(parts, "sslmode=disable")
	}
	if dbName == "" {
		dbName = "postgres"
	}
	parts = append(parts, connPart("dbname", dbName))

	return strings.Join(parts, " ")
}
