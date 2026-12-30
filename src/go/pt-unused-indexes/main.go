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

// pt-unused-indexes finds indexes that no query has used on any server of a MySQL topology (the primary, its
// replicas, Galera / Percona XtraDB Cluster peers and Aurora instances), and prints the statements that make them
// invisible or drop them.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/alecthomas/kong"

	"github.com/percona/percona-toolkit/src/go/lib/config"
	"github.com/percona/percona-toolkit/src/go/lib/versioncheck"
	"github.com/percona/percona-toolkit/src/go/pt-unused-indexes/unusedindexes"
)

const toolName = "pt-unused-indexes"

// Set with -ldflags "-X main.Version=... -X main.Build=... -X main.GoVersion=... -X main.Commit=...", as for
// the other toolkit tools.
var (
	Version   = "0.1.0"
	Commit    = "unknown"
	Build     = "unknown"
	GoVersion = ""
)

const (
	exitOK    = 0
	exitError = 1
)

// options are the command-line options, parsed with kong and the toolkit's lib/config, as for the other Go tools.
// Configuration files (see config.Setup) give defaults: one option per line, "option" or "option=value".
type options struct {
	config.ConfigFlag

	Primary []string `arg:"" optional:"" name:"primary" placeholder:"PRIMARY" help:"The server to start from: a DSN (h=host,P=3306,u=user; keys h P u p S F A), alias=host:port, host:port, or an alias of --inventory."`

	Inventory       string  `name:"inventory" placeholder:"FILE" group:"Topology" help:"Nodes to consider, one per line: alias=host:port, host:port, or a DSN."`
	Replicas        string  `name:"replicas" placeholder:"LIST" group:"Topology" help:"More nodes, comma-separated: alias=host:port,host:port."`
	RecursionMethod string  `name:"recursion-method" placeholder:"LIST" default:"processlist,hosts" group:"Topology" help:"How to find replicas (default processlist,hosts): processlist (the hosts of the Binlog Dump threads, needs PROCESS; a replica still not found stops the check, see --force), hosts (SHOW REPLICAS, for replicas that set report_host), dsn=D=db,t=tbl (the dsn column of that table, as in pt-table-checksum; then no other discovery), none (only PRIMARY, --inventory and --replicas)."`
	Force           bool    `name:"force" group:"Topology" help:"Continue when a server of the topology cannot be checked, using the servers that can (unsafe: an index may be in use on the missing one)."`
	MinUptime       float64 `name:"min-uptime" placeholder:"DAYS" default:"7" group:"Topology" help:"Warn about servers up for less than DAYS days (default 7; 0 disables); usage statistics start again at every restart."`

	Databases       string `name:"databases" short:"d" placeholder:"LIST" group:"Filters" help:"Check only these databases."`
	IgnoreDatabases string `name:"ignore-databases" placeholder:"LIST" group:"Filters" help:"Do not check these databases."`
	Tables          string `name:"tables" short:"t" placeholder:"LIST" group:"Filters" help:"Check only these tables (table or db.table)."`
	IgnoreTables    string `name:"ignore-tables" placeholder:"LIST" group:"Filters" help:"Do not check these tables."`

	Action    string `name:"action" enum:"invisible,drop,both" default:"invisible" group:"Output" help:"Statements to print: invisible, drop, or both (MariaDB: IGNORED instead of INVISIBLE)."`
	Format    string `name:"format" enum:"text,json" default:"text" group:"Output" help:"Output format: text or json."`
	NoSummary bool   `name:"no-summary" aliases:"quiet-summary" group:"Output" help:"Print only the statements, not the table of indexes."`
	Color     string `name:"color" enum:"auto,always,never" default:"auto" group:"Output" help:"Colors: auto, always, never."`

	Host           string  `name:"host" short:"h" group:"Connection" help:"Host (a default for PRIMARY and every other server)."`
	Port           string  `name:"port" short:"P" group:"Connection" help:"Port."`
	User           string  `name:"user" short:"u" group:"Connection" help:"User."`
	Password       *string `name:"password" short:"p" group:"Connection" help:"Password."`
	Socket         string  `name:"socket" short:"S" placeholder:"FILE" group:"Connection" help:"Socket file."`
	DefaultsFile   string  `name:"defaults-file" short:"F" placeholder:"FILE" group:"Connection" help:"Read user, password, host, port and socket from its [client] section (default ~/.my.cnf when it exists)."`
	Charset        string  `name:"charset" short:"A" group:"Connection" help:"Character set."`
	AskPass        bool    `name:"ask-pass" group:"Connection" help:"Prompt for the password."`
	SSLMode        string  `name:"ssl-mode" placeholder:"MODE" default:"preferred" group:"Connection" help:"disabled, preferred (default), required, verify_identity."`
	ConnectTimeout int     `name:"connect-timeout" placeholder:"SECS" default:"5" group:"Connection" help:"Connection timeout in seconds (default 5)."`

	VersionCheck bool             `name:"version-check" negatable:"" default:"true" help:"Check for a newer version of the tool (--no-version-check to disable)."`
	Version      kong.VersionFlag `name:"version" help:"Show the version and exit."`
	Help         helpFlag         `name:"help" help:"Show this help and exit."`
}

// helpFlag is --help. kong's default help flag takes -h, which the toolkit tools use for --host.
type helpFlag bool

func (h helpFlag) BeforeReset(ctx *kong.Context) error {
	if err := ctx.PrintUsage(false); err != nil {
		return err
	}
	ctx.Kong.Exit(0)
	return nil
}

// versionText is the version in the format of the other Go tools of the toolkit.
func versionText() string {
	goVersion := GoVersion
	if goVersion == "" {
		goVersion = runtime.Version()
	}
	return fmt.Sprintf("%s\nVersion %s\nBuild: %s using %s\nCommit: %s", toolName, Version, Build, goVersion, Commit)
}

const description = `Finds indexes that no query has used on any server of a MySQL topology, and prints the statements that make them invisible (or drop them). An index unused on the primary can still serve the reports on a replica, so pt-unused-indexes checks sys.schema_unused_indexes on every server it finds and keeps only the indexes unused everywhere. It only reads; it never runs the statements it prints.

IMPORTANT: the result is reliable only if, on every server, performance_schema is ON, the instrument wait/io/table/sql/handler and the consumer global_instrumentation are enabled, and they have been enabled long enough to see the whole workload (a full business cycle, including weekly or monthly jobs). Usage is counted only from the time they were enabled (or the server restarted): an index used by a job that has not run since then looks unused. pt-unused-indexes checks that they are enabled now, but cannot tell since when.

From PRIMARY it finds the rest of the topology: replicas and their replicas (see --recursion-method), circular replication included; Galera / Percona XtraDB Cluster peers; Aurora MySQL instances; and the nodes of --inventory and --replicas that replicate from a server found, or share its Galera or Aurora cluster. Replicas and peers use PRIMARY's user and password. System schemas are never checked; primary keys, unique keys and indexes that back a foreign key are left out.

Configuration files: /etc/percona-toolkit/percona-toolkit.conf, /etc/percona-toolkit/pt-unused-indexes.conf, ~/.percona-toolkit.conf, ~/.pt-unused-indexes.conf (one option per line, e.g. "user=percona" or "action=drop"), or the files of --config (must be the first option).

Exit status: 0 the check ran (whether or not it found unused indexes); 1 error, or a server of the topology could not be checked (without --force).`

// kongExit carries an exit status out of kong (help, version, or an invalid option).
type kongExit int

// parseOptions parses the configuration files and the command line. done is true when the tool must exit with
// status code: after --help or --version, or on an error, which it has printed.
func parseOptions(args []string, stdout, stderr io.Writer) (o *options, positional []string, code int, done bool) {
	o = &options{}
	saved := os.Args
	os.Args = append([]string{toolName}, args...) // config.Setup reads os.Args
	defer func() { os.Args = saved }()
	defer func() {
		if r := recover(); r != nil {
			e, ok := r.(kongExit)
			if !ok {
				panic(r)
			}
			o, positional, code, done = nil, nil, exitOK, true
			if e != 0 {
				code = exitError
			}
		}
	}()
	_, passthrough, err := config.Setup(toolName, o,
		kong.Description(description),
		kong.NoDefaultHelp(),
		kong.Writers(stdout, stderr),
		kong.Exit(func(c int) { panic(kongExit(c)) }),
		kong.Vars{"version": versionText()},
	)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s\n", toolName, err)
		return nil, nil, exitError, true
	}
	return o, append(append([]string{}, o.Primary...), passthrough...), exitOK, false
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "%s: %s\n", toolName, fmt.Sprintf(format, a...))
		return exitError
	}
	o, positional, code, done := parseOptions(args, stdout, stderr)
	if done {
		return code
	}
	if len(positional) != 1 {
		if len(positional) == 0 {
			return fail("give the PRIMARY server, e.g. %s h=10.0.0.1\nRun %s --help for the options.", toolName, toolName)
		}
		return fail("give one PRIMARY server; got %d arguments (%s)", len(positional), strings.Join(positional, " "))
	}
	if o.MinUptime < 0 || o.ConnectTimeout <= 0 {
		return fail("--min-uptime must be 0 or more and --connect-timeout more than 0")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	c, err := newChecker(ctx, o, positional[0], stdout, stderr)
	if err != nil {
		return fail("%s", err)
	}
	defer c.close()
	if o.VersionCheck {
		advice, err := versioncheck.CheckUpdates(toolName, Version)
		if err != nil {
			fmt.Fprintf(stderr, "cannot check version updates: %s\n", err)
		} else if advice != "" {
			fmt.Fprintf(stderr, "%s\n", advice)
		}
	}
	return c.check()
}

// defaults builds the DSN defaults from the connection options.
func (o *options) defaults() (dsn, error) {
	d := dsn{Host: o.Host, Port: o.Port, User: o.User, Socket: o.Socket, Charset: o.Charset, DefaultsFile: o.DefaultsFile}
	if o.Password != nil {
		d.Password, d.passwordSet = *o.Password, true
	}
	if o.AskPass {
		pw, err := askPass("Enter password: ")
		if err != nil {
			return d, err
		}
		d.Password, d.passwordSet = pw, true
	}
	return d, nil
}

// parseSpec parses alias=host:port, host:port or host.
func parseSpec(s string) (unusedindexes.Node, error) {
	s = strings.TrimSpace(s)
	alias, hostPort, hasAlias := strings.Cut(s, "=")
	alias, hostPort = strings.TrimSpace(alias), strings.TrimSpace(hostPort)
	if !hasAlias {
		hostPort = alias
	}
	host, port := hostPort, 3306
	if h, p, err := net.SplitHostPort(hostPort); err == nil {
		n, err := strconv.Atoi(p)
		if err != nil || n <= 0 || n > 65535 {
			return unusedindexes.Node{}, fmt.Errorf("invalid port in %q", s)
		}
		host, port = h, n
	}
	if host == "" || alias == "" {
		return unusedindexes.Node{}, fmt.Errorf("invalid node %q (expected alias=host:port, host:port or host)", s)
	}
	a := unusedindexes.Addr{Host: host, Port: port}
	if !hasAlias {
		alias = a.String()
	}
	return unusedindexes.Node{Alias: alias, Addr: a}, nil
}

// dsnNode makes a node from a DSN string.
func dsnNode(s string) (unusedindexes.Node, error) {
	d, err := parseDSN(s)
	if err != nil {
		return unusedindexes.Node{}, err
	}
	port := 3306
	if d.Port != "" {
		if port, err = strconv.Atoi(d.Port); err != nil {
			return unusedindexes.Node{}, fmt.Errorf("invalid port in DSN %q", s)
		}
	}
	a := unusedindexes.Addr{Host: orStr(d.Host, "localhost"), Port: port}
	return unusedindexes.Node{Alias: a.String(), Addr: a, DSN: s}, nil
}

func parseNode(s string) (unusedindexes.Node, error) {
	if looksLikeDSN(s) {
		return dsnNode(s)
	}
	return parseSpec(s)
}

func loadInventory(path string) ([]unusedindexes.Node, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("inventory: %w", err)
	}
	var nodes []unusedindexes.Node
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		n, err := parseNode(line)
		if err != nil {
			return nil, fmt.Errorf("inventory %s line %d: %w", path, i+1, err)
		}
		nodes = append(nodes, n)
	}
	return nodes, nil
}

func splitList(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// liveProber connects to the servers with the primary's credentials (or a node's own DSN).
type liveProber struct {
	base    dsn
	sslMode string
	timeout time.Duration
	dbs     map[string]*sql.DB
}

func (p *liveProber) connect(ctx context.Context, n unusedindexes.Node) (*sql.DB, error) {
	key := "addr:" + strings.ToLower(n.Addr.String())
	if n.DSN != "" {
		key = "dsn:" + n.DSN
	}
	if db, ok := p.dbs[key]; ok {
		return db, nil
	}
	d := dsn{Host: n.Addr.Host, Port: strconv.Itoa(n.Addr.Port)}
	if n.DSN != "" {
		var err error
		if d, err = parseDSN(n.DSN); err != nil {
			return nil, err
		}
	}
	d.fill(p.base)
	db, err := d.open(p.sslMode, p.timeout)
	if err != nil {
		return nil, err
	}
	pctx, cancel := context.WithTimeout(ctx, p.timeout+time.Second)
	defer cancel()
	if err := db.PingContext(pctx); err != nil {
		db.Close()
		return nil, err
	}
	p.dbs[key] = db
	return db, nil
}

func (p *liveProber) Probe(ctx context.Context, n unusedindexes.Node) (unusedindexes.Meta, error) {
	db, err := p.connect(ctx, n)
	if err != nil {
		return unusedindexes.Meta{}, err
	}
	return unusedindexes.Probe(ctx, db)
}

func (p *liveProber) close() {
	for _, db := range p.dbs {
		db.Close()
	}
}

type checker struct {
	ctx     context.Context
	o       *options
	out     io.Writer
	stderr  io.Writer
	primary unusedindexes.Node
	pool    []unusedindexes.Node
	methods unusedindexes.Methods
	filter  unusedindexes.Filter
	prober  *liveProber
	col     colors
	rep     report
}

func newChecker(ctx context.Context, o *options, primaryArg string, stdout, stderr io.Writer) (*checker, error) {
	c := &checker{ctx: ctx, o: o, out: stdout, stderr: stderr, col: newColors(o.Color, stdout)}
	if o.Format == "json" {
		c.col = colors{}
	}
	c.filter = unusedindexes.Filter{Databases: splitList(o.Databases), IgnoreDatabases: splitList(o.IgnoreDatabases),
		Tables: splitList(o.Tables), IgnoreTables: splitList(o.IgnoreTables)}
	defaults, err := o.defaults()
	if err != nil {
		return nil, err
	}

	// The nodes to consider.
	if o.Inventory != "" {
		if c.pool, err = loadInventory(o.Inventory); err != nil {
			return nil, err
		}
	}
	for _, s := range splitList(o.Replicas) {
		n, err := parseSpec(s)
		if err != nil {
			return nil, fmt.Errorf("--replicas: %w", err)
		}
		c.pool = append(c.pool, n)
	}

	// The primary: a DSN, an inventory alias, or a node spec.
	base := defaults
	switch {
	case looksLikeDSN(primaryArg):
		d, err := parseDSN(primaryArg)
		if err != nil {
			return nil, err
		}
		d.fill(defaults)
		base = d
		base.Database, base.Table = "", ""
		if c.primary, err = dsnNode(primaryArg); err != nil {
			return nil, err
		}
		if d.Host == "" && d.Socket != "" {
			c.primary.Alias = d.Socket
		}
	default:
		found := false
		if !strings.ContainsAny(primaryArg, "=:") {
			for _, n := range c.pool {
				if n.Alias == primaryArg {
					c.primary, found = n, true
					break
				}
			}
		}
		if !found {
			if c.primary, err = parseSpec(primaryArg); err != nil {
				return nil, err
			}
			if o.Inventory != "" && !strings.ContainsAny(primaryArg, "=:") {
				return nil, fmt.Errorf("primary %q is not an alias in %s (give alias=host:port or a DSN)", primaryArg, o.Inventory)
			}
		}
	}
	// The pool must not contain the primary itself.
	var pool []unusedindexes.Node
	for _, n := range c.pool {
		if n.Alias != c.primary.Alias && !strings.EqualFold(n.Addr.String(), c.primary.Addr.String()) {
			pool = append(pool, n)
		}
	}
	c.pool = pool

	if base.DefaultsFile == "" {
		if home, err := os.UserHomeDir(); err == nil {
			if f := filepath.Join(home, ".my.cnf"); fileExists(f) {
				base.DefaultsFile = f
			}
		}
	}
	c.prober = &liveProber{base: base, sslMode: o.SSLMode, timeout: time.Duration(o.ConnectTimeout) * time.Second,
		dbs: map[string]*sql.DB{}}

	for _, m := range splitList(o.RecursionMethod) {
		switch {
		case m == "processlist":
			c.methods.Processlist = true
		case m == "hosts":
			c.methods.Hosts = true
		case m == "none":
			c.methods.None = true
		case strings.HasPrefix(m, "dsn="):
			// dsn=D=db,t=tbl: the comma split above broke it apart; take the rest of the option value.
			rest := o.RecursionMethod[strings.Index(o.RecursionMethod, "dsn=")+4:]
			nodes, err := c.dsnTable(rest, base)
			if err != nil {
				return nil, err
			}
			c.methods.Explicit = nodes
			c.methods.None = true // like pt-table-checksum: the table lists the replicas
			return c, nil
		default:
			return nil, fmt.Errorf("invalid --recursion-method %q (processlist, hosts, dsn=DSN, none)", m)
		}
	}
	return c, nil
}

// dsnTable reads the replicas from a DSN table: SELECT dsn FROM db.tbl ORDER BY id.
func (c *checker) dsnTable(s string, base dsn) ([]unusedindexes.Node, error) {
	d, err := parseDSN(s)
	if err != nil {
		return nil, fmt.Errorf("--recursion-method dsn=: %w", err)
	}
	if d.Database == "" || d.Table == "" {
		return nil, fmt.Errorf("--recursion-method dsn= needs D= and t=, e.g. dsn=D=percona,t=dsns")
	}
	d.fill(base)
	if d.Host == "" && d.Socket == "" {
		d.Host, d.Port = c.primary.Addr.Host, strconv.Itoa(c.primary.Addr.Port)
	}
	db, err := d.open(c.o.SSLMode, time.Duration(c.o.ConnectTimeout)*time.Second)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	q := "SELECT dsn FROM " + quoteName(d.Database) + "." + quoteName(d.Table) + " ORDER BY id"
	rows, err := db.QueryContext(c.ctx, q)
	if err != nil {
		return nil, fmt.Errorf("read the DSN table: %w", err)
	}
	defer rows.Close()
	var nodes []unusedindexes.Node
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		n, err := dsnNode(s)
		if err != nil {
			return nil, fmt.Errorf("DSN table: %w", err)
		}
		nodes = append(nodes, n)
	}
	return nodes, rows.Err()
}

func quoteName(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" }

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func (c *checker) close() { c.prober.close() }

func (c *checker) printf(format string, a ...any) {
	if c.o.Format == "text" {
		fmt.Fprintf(c.out, format, a...)
	}
}

func (c *checker) warn(format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	c.rep.Warnings = append(c.rep.Warnings, msg)
}

// check runs the three steps: resolve the topology, read the unused indexes of every server, intersect them.
func (c *checker) check() int {
	k := c.col
	c.rep.Tool, c.rep.Version, c.rep.Action = toolName, Version, c.o.Action

	c.printf("\n%s=== Step 1: Discovering topology ===%s\n", k.boldCyan, k.reset)
	c.printf("Mapping the topology from the primary %s%s%s...\n", k.bold, c.primary.Label(), k.reset)
	topo, err := unusedindexes.Resolve(c.ctx, c.primary, c.pool, c.methods, c.prober)
	if err != nil {
		return c.fatal("%s\nAborting: the topology cannot be resolved without the primary.", err)
	}
	primary := topo.Members[0]
	c.rep.Primary = primary.Label()
	c.printf("\nResolved topology (%d %s):\n", len(topo.Members), plural(len(topo.Members), "server", "servers"))
	for _, m := range topo.Members {
		c.printf("  %-40s %s\n", m.Label(), k.dim+m.Reason+k.reset)
	}
	for _, n := range topo.Notes {
		c.printf("  %s%s%s\n", k.dim, n, k.reset)
	}
	for _, n := range topo.Excluded {
		c.rep.Excluded = append(c.rep.Excluded, n.Label())
	}
	if len(topo.Excluded) > 0 {
		c.printf("Not in this topology (left out): %s\n", labels(topo.Excluded))
	}
	var unreachable []unusedindexes.Failure
	for _, f := range topo.Failures {
		if !f.Required {
			unreachable = append(unreachable, f)
			c.rep.Unreachable = append(c.rep.Unreachable, nodeReport{Alias: f.Alias, Address: f.Addr.String(),
				Status: "unreachable", Error: f.Err.Error()})
		}
	}
	if len(unreachable) > 0 {
		c.printf("\n%s⚠  CONNECTION WARNING:%s\n", k.boldRed, k.reset)
		c.printf("%sThese inventory nodes could not be reached, so it is unknown whether they belong to this topology:%s\n", k.yellow, k.reset)
		for _, f := range unreachable {
			c.printf("  - %s: %v\n", f.Label(), f.Err)
		}
		c.printf("%sIf they do, an index unused here may still be used there.%s\n", k.yellow, k.reset)
		c.warn("%d inventory node(s) could not be reached and were left out: %s", len(unreachable), failureLabels(unreachable))
	}

	c.printf("\n%s=== Step 2: Checking unused indexes on each server ===%s\n", k.boldCyan, k.reset)
	var sets []map[unusedindexes.Key]bool
	var failed []nodeReport
	for _, f := range topo.Required() {
		failed = append(failed, nodeReport{Alias: f.Alias, Address: f.Addr.String(), FoundBy: f.Reason, Status: "failed",
			Error: f.Err.Error()})
	}
	for _, m := range topo.Members {
		nr := nodeReport{Alias: m.Alias, Address: m.Addr.String(), FoundBy: m.Reason, Role: "replica",
			Version: m.Version, UptimeSeconds: m.Uptime, Status: "ok"}
		role := k.yellow + "[REPLICA/PEER]" + k.reset
		if m.Primary {
			nr.Role, role = "primary", k.green+"[PRIMARY]"+k.reset
		}
		days := float64(m.Uptime) / 86400
		c.printf("Checking %s %s%s%s - %s - uptime %.1f days\n", role, k.bold, m.Label(), k.reset, m.Version, days)
		if c.o.MinUptime > 0 && days < c.o.MinUptime {
			c.warn("%s has been up for only %.1f days (threshold %g); its usage statistics may not cover the full workload",
				m.Label(), days, c.o.MinUptime)
		}
		set, err := c.unused(m)
		if err != nil {
			nr.Status, nr.Error = "failed", err.Error()
			c.printf("  └─ %sFAILED: %v%s\n", k.red, err, k.reset)
			if m.Primary {
				return c.fatal("cannot check the primary %s: %v\nAborting: the result needs the primary's index usage.", m.Label(), err)
			}
			failed = append(failed, nr)
			continue
		}
		nr.UnusedCandidates = len(set)
		c.printf("  └─ Found %d unused index %s on this server.\n", len(set), plural(len(set), "candidate", "candidates"))
		c.rep.Nodes = append(c.rep.Nodes, nr)
		sets = append(sets, set)
	}

	c.rep.Gaps = topo.Gaps
	if len(failed) > 0 || len(topo.Gaps) > 0 {
		if !c.o.Force {
			c.rep.Nodes = append(c.rep.Nodes, failed...)
			var b strings.Builder
			if len(failed) > 0 {
				b.WriteString("these servers of the topology could not be checked:\n")
				for _, f := range failed {
					fmt.Fprintf(&b, "  - %s (%s): %s\n", f.label(), f.FoundBy, f.Error)
				}
			}
			if len(topo.Gaps) > 0 {
				b.WriteString("some replicas were not found:\n")
				for _, g := range topo.Gaps {
					fmt.Fprintf(&b, "  - %s\n", g)
				}
				b.WriteString("Add the missing replicas to --inventory or --replicas (alias=host:port), or set report_host\n" +
					"and report_port on them so SHOW REPLICAS lists them. If a connection is a binlog reader (Debezium,\n" +
					"mysqlbinlog, ...) and not a replica, use --recursion-method hosts or --force.\n")
			}
			b.WriteString("Aborting: an index is safe to remove only if it is unused on every server.\n" +
				"Fix the problem above, or re-run with --force to use the servers that were checked (unsafe).")
			return c.fatal("%s", b.String())
		}
		for _, g := range topo.Gaps {
			c.warn("--force: %s", g)
		}
		c.rep.Partial = true
		c.rep.Nodes = append(c.rep.Nodes, failed...)
		if len(failed) > 0 {
			c.printf("\n%s⚠  --force: these servers were not checked:%s\n", k.boldRed, k.reset)
			for _, f := range failed {
				c.printf("  - %s: %s\n", f.label(), f.Error)
			}
			c.warn("--force: %d server(s) of the topology were not checked; an index reported here may be in use on them", len(failed))
		}
	}
	if len(c.rep.Warnings) > 0 && c.o.Format == "text" {
		c.printf("\n%s⚠  WARNINGS:%s\n", k.boldYellow, k.reset)
		for _, w := range c.rep.Warnings {
			c.printf("  - %s\n", w)
		}
	}

	keys := unusedindexes.Intersect(sets)
	var indexes []unusedindexes.Index
	if len(keys) > 0 {
		db, err := c.prober.connect(c.ctx, primary.Node)
		if err == nil {
			indexes, err = unusedindexes.Describe(c.ctx, db, keys)
		}
		if err != nil {
			return c.fatal("cannot read the index definitions on the primary: %v", err)
		}
	}
	stmts, err := unusedindexes.DDL(indexes, c.o.Action, primary.Flavor(), primary.Version)
	if err != nil {
		return c.fatal("%s", err)
	}
	for _, s := range stmts {
		c.rep.Indexes = append(c.rep.Indexes, indexReport{Schema: s.Schema, Table: s.Table, Index: s.Key.Index,
			Columns: s.Columns, Unique: s.Unique, Visible: s.Visible, Apply: s.Apply, Undo: s.Undo, Note: s.Note})
	}
	c.rep.Servers = len(sets)

	if c.o.Format == "json" {
		if c.rep.Indexes == nil {
			c.rep.Indexes = []indexReport{}
		}
		enc := json.NewEncoder(c.out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(c.rep); err != nil {
			fmt.Fprintf(c.stderr, "%s: %v\n", toolName, err)
			return exitError
		}
		return exitOK
	}
	c.printText(stmts)
	return exitOK
}

func (c *checker) printText(stmts []unusedindexes.Statements) {
	k := c.col
	if len(stmts) == 0 {
		c.printf("\n%sNo unused indexes found across the topology (%d %s checked).%s\n\n", k.green, c.rep.Servers,
			plural(c.rep.Servers, "server", "servers"), k.reset)
		return
	}
	if !c.o.NoSummary {
		c.printf("\n%s=== Step 3: Intersecting unused indexes across the topology ===%s\n", k.boldCyan, k.reset)
		c.printf("\n%sUnused on ALL %d checked %s:%s\n", k.bold, c.rep.Servers, plural(c.rep.Servers, "server", "servers"), k.reset)
		line := strings.Repeat("=", 100)
		c.printf("%s\n%-20s | %-28s | %-24s | %s\n%s\n", line, "SCHEMA", "TABLE", "INDEX NAME", "COLUMNS", strings.Repeat("-", 100))
		for _, s := range stmts {
			name := s.Key.Index
			note := strings.Join(s.Columns, ", ")
			if s.Unique {
				note += " (unique)"
			}
			if s.Note != "" {
				note += " (" + s.Note + ")"
			}
			c.printf("%-20s | %-28s | %s%-24s%s | %s\n", s.Schema, s.Table, k.red, name, k.reset, note)
		}
		c.printf("%s\n\n%sTotal candidate indexes: %d%s\n", line, k.boldGreen, len(stmts), k.reset)
	}
	c.printf("\n%sGenerated DDL statements (run on the primary %s):%s\n", k.bold, c.rep.Primary, k.reset)
	c.printf("%s\n", strings.Repeat("-", 100))
	for _, s := range stmts {
		if len(s.Apply) == 0 {
			c.printf("-- %s: %s\n", s.Key.String(), s.Note)
		}
		for _, a := range s.Apply {
			c.printf("%s\n", a)
		}
	}
	var undo []string
	for _, s := range stmts {
		undo = append(undo, s.Undo...)
	}
	if len(undo) > 0 {
		c.printf("\n-- To undo:\n")
		for _, u := range undo {
			c.printf("-- %s\n", u)
		}
	}
	c.printf("%s\n\n", strings.Repeat("-", 100))
}

// unused reads one server's unused indexes, after checking its usage statistics can be trusted.
func (c *checker) unused(m unusedindexes.Member) (map[unusedindexes.Key]bool, error) {
	db, err := c.prober.connect(c.ctx, m.Node)
	if err != nil {
		return nil, err
	}
	if problems := unusedindexes.CheckInstrumentation(c.ctx, db); len(problems) > 0 {
		return nil, errors.New(strings.Join(problems, "; "))
	}
	set, err := unusedindexes.UnusedIndexes(c.ctx, db)
	if err != nil {
		return nil, err
	}
	return c.filter.Apply(set), nil
}

func (c *checker) fatal(format string, a ...any) int {
	msg := fmt.Sprintf(format, a...)
	if c.o.Format == "json" {
		c.rep.Error = msg
		enc := json.NewEncoder(c.out)
		enc.SetIndent("", "  ")
		_ = enc.Encode(c.rep)
	}
	fmt.Fprintf(c.stderr, "\n%s%s: %s%s\n", c.col.boldRed, toolName, msg, c.col.reset)
	return exitError
}

type nodeReport struct {
	Alias            string `json:"alias"`
	Address          string `json:"address"`
	Role             string `json:"role,omitempty"`
	FoundBy          string `json:"found_by,omitempty"`
	Version          string `json:"version,omitempty"`
	UptimeSeconds    int64  `json:"uptime_seconds,omitempty"`
	UnusedCandidates int    `json:"unused_candidates"`
	Status           string `json:"status"`
	Error            string `json:"error,omitempty"`
}

func (n nodeReport) label() string {
	if n.Alias == "" || n.Alias == n.Address {
		return n.Address
	}
	return n.Alias + " (" + n.Address + ")"
}

type indexReport struct {
	Schema  string   `json:"schema"`
	Table   string   `json:"table"`
	Index   string   `json:"index"`
	Columns []string `json:"columns"`
	Unique  bool     `json:"unique"`
	Visible bool     `json:"visible"`
	Apply   []string `json:"statements"`
	Undo    []string `json:"undo"`
	Note    string   `json:"note,omitempty"`
}

type report struct {
	Tool        string        `json:"tool"`
	Version     string        `json:"version"`
	Primary     string        `json:"primary"`
	Action      string        `json:"action"`
	Servers     int           `json:"servers_checked"`
	Partial     bool          `json:"partial"`
	Nodes       []nodeReport  `json:"servers"`
	Unreachable []nodeReport  `json:"unreachable_inventory_nodes,omitempty"`
	Excluded    []string      `json:"excluded_inventory_nodes,omitempty"`
	Gaps        []string      `json:"missing_replicas,omitempty"`
	Warnings    []string      `json:"warnings,omitempty"`
	Indexes     []indexReport `json:"unused_indexes"`
	Error       string        `json:"error,omitempty"`
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func labels(nodes []unusedindexes.Node) string {
	var out []string
	for _, n := range nodes {
		out = append(out, n.Label())
	}
	return strings.Join(out, ", ")
}

func failureLabels(fs []unusedindexes.Failure) string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Label())
	}
	return strings.Join(out, ", ")
}

type colors struct {
	reset, bold, dim, red, green, yellow, boldRed, boldGreen, boldYellow, boldCyan string
}

func newColors(mode string, w io.Writer) colors {
	on := mode == "always"
	if mode == "auto" {
		f, ok := w.(*os.File)
		if ok {
			st, err := f.Stat()
			on = err == nil && st.Mode()&os.ModeCharDevice != 0 && os.Getenv("TERM") != "dumb" && os.Getenv("NO_COLOR") == ""
		}
	}
	if !on {
		return colors{}
	}
	return colors{reset: "\033[0m", bold: "\033[1m", dim: "\033[2m", red: "\033[91m", green: "\033[92m", yellow: "\033[93m",
		boldRed: "\033[1;91m", boldGreen: "\033[1;92m", boldYellow: "\033[1;93m", boldCyan: "\033[1;96m"}
}
