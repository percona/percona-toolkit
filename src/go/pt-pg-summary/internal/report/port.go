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
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const needsMonitor = "not readable: " + needsPgMonitor

func reportOnPort(c *Context) string {
	title := "Report On Port"
	if p := c.Internal("port"); p != "" {
		title += " " + p
	}
	out := Section(title)

	srv := c.Rows("server")
	get := func(col string) *string { return srv.Get(0, col) }
	missing := c.Missing("server")
	fromServer := func(name string, value func() string) {
		if missing != "" {
			out += NameVal(name, "("+missing+")")
			return
		}
		out += NameVal(name, value())
	}

	fromServer("User", func() string { return Dash(get("current_user")) + " (" + endpoint(c, get) + ")" })
	fromServer("Time", func() string { return serverTime(c, get("now")) })
	out += NameVal("Hostname", hostname(c, get("server_addr")))
	fromServer("Version", func() string { return "PostgreSQL " + pgVersion(Dash(get("server_version_num"))) })
	fromServer("Built On", func() string { return builtOn(Dash(get("version"))) })
	fromServer("Started", func() string { return started(get("postmaster_start_time"), get("now")) })
	out += NameVal("Databases", databaseCount(c))
	datadir, ok := c.Setting("data_directory")
	if !ok || datadir == "" {
		datadir = "(" + settingsReason(c) + ")"
	}
	out += NameVal("Datadir", datadir)
	out += NameVal("Processes", processes(c))
	fromServer("Replication", func() string { return replication(c, get("is_in_recovery")) })
	if v, ok := pidfile(c); ok {
		out += NameVal("Pidfile", v)
	}
	return out
}

func settingsReason(c *Context) string {
	if m := c.Missing("settings"); m != "" {
		return m
	}
	return needsMonitor
}

func endpoint(c *Context, get func(string) *string) string {
	if c.Internal("via_socket") == "true" {
		if dir := socketDir(c); dir != "" {
			return "socket " + dir
		}
		return "socket"
	}
	if addr := get("server_addr"); addr != nil {
		return net.JoinHostPort(*addr, Dash(get("server_port")))
	}
	return net.JoinHostPort(orDash(c.Internal("connect_host")), orDash(c.Internal("connect_port")))
}

func socketDir(c *Context) string {
	if h := c.Internal("connect_host"); isSocketPath(h) {
		return h
	}
	dirs, ok := c.Setting("unix_socket_directories")
	if !ok {
		return ""
	}
	first, _, _ := strings.Cut(dirs, ",")
	return strings.Trim(strings.TrimSpace(first), `"`)
}

func isSocketPath(h string) bool {
	return filepath.IsAbs(h) || strings.HasPrefix(h, "@")
}

func hostname(c *Context, addr *string) string {
	host := c.Internal("connect_host")
	switch {
	case c.Internal("locality") == "local":
		host = c.Internal("hostname")
	case c.Internal("via_socket") == "true":
		return c.NotLocal()
	case addr == nil || *addr == host:
	case host == "", isSocketPath(host):
		host = *addr
	default:
		host += " (" + *addr + ")"
	}
	if host == "" {
		return "(not collected)"
	}
	return host
}

func parseServerTime(v *string) (time.Time, bool) {
	if v == nil {
		return time.Time{}, false
	}
	for _, layout := range []string{"2006-01-02 15:04:05-07", "2006-01-02 15:04:05-07:00", "2006-01-02 15:04:05-07:00:00"} {
		if t, err := time.Parse(layout, *v); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func serverTime(c *Context, now *string) string {
	t, ok := parseServerTime(now)
	if !ok {
		return Dash(now)
	}
	out := t.Format("2006-01-02 15:04:05")
	if tz, ok := c.Setting("TimeZone"); ok && tz != "" {
		out += " (" + tz + ")"
	}
	return out
}

func pgVersion(num string) string {
	n, err := strconv.Atoi(num)
	switch {
	case err != nil || n <= 0:
		return num
	case n >= 100000:
		return fmt.Sprintf("%d.%d", n/10000, n%10000)
	}
	return fmt.Sprintf("%d.%d.%d", n/10000, n/100%100, n%100)
}

func builtOn(version string) string {
	s := strings.TrimSuffix(strings.TrimSpace(version), ", 64-bit")
	if _, after, ok := strings.Cut(s, " on "); ok {
		s = after
	}
	platform, compiler, ok := strings.Cut(s, ", compiled by ")
	if !ok {
		return s
	}
	return platform + ", " + compiler
}

func started(start, now *string) string {
	st, ok := parseServerTime(start)
	if !ok {
		return Dash(start)
	}
	out := st.Format("2006-01-02 15:04")
	nt, ok := parseServerTime(now)
	if !ok {
		return out
	}
	up := max(nt.Sub(st), 0)
	secs := int64(up / time.Second)
	return fmt.Sprintf("%s (up %d+%02d:%02d:%02d)", out, secs/86400, secs/3600%24, secs/60%60, secs%60)
}

func databaseCount(c *Context) string {
	if m := c.Missing("databases"); m != "" {
		return "(" + m + ")"
	}
	return strconv.Itoa(len(c.Rows("databases").Rows))
}

func processes(c *Context) string {
	if m := c.Missing("activity"); m != "" {
		return "(" + m + ")"
	}
	r := c.Rows("activity")
	connected, active, hidden := 0, 0, false
	for i := range r.Rows {
		bt := r.Get(i, "backend_type")
		if bt == nil {
			hidden = true
			continue
		}
		if *bt != "client backend" {
			continue
		}
		connected++
		if s := r.Get(i, "state"); s != nil && *s == "active" {
			active++
		}
	}
	out := fmt.Sprintf("%d connected, %d active", connected, active)
	if hidden {
		out += " (other sessions " + needsMonitor + ")"
	}
	return out
}

func replication(c *Context, inRecovery *string) string {
	replicas := "replicas (" + c.Missing("replication") + ")"
	if c.Missing("replication") == "" {
		replicas = fmt.Sprintf("has %d replicas connected", len(c.Rows("replication").Rows))
	}
	switch Dash(inRecovery) {
	case "false":
		return "Is not a replica, " + replicas
	case "true":
		return "Is a replica" + upstream(c) + ", " + replicas
	}
	return "-"
}

func upstream(c *Context) string {
	if m := c.Missing("wal-receiver"); m != "" {
		return " (upstream " + m + ")"
	}
	r := c.Rows("wal-receiver")
	if len(r.Rows) == 0 {
		return " (WAL receiver not running)"
	}
	host, port, status := r.Get(0, "sender_host"), r.Get(0, "sender_port"), r.Get(0, "status")
	if host == nil && status == nil {
		return " (upstream " + needsMonitor + ")"
	}
	return " of " + net.JoinHostPort(Dash(host), Dash(port)) + " (" + Dash(status) + ")"
}

func pidfile(c *Context) (string, bool) {
	pid := c.Internal("postmaster_pid")
	if c.Internal("locality") != "local" || pid == "" {
		return "", false
	}
	for _, in := range localInstances(c) {
		if strconv.Itoa(in.pid) != pid {
			continue
		}
		state := "not readable"
		if in.pidFile {
			state = "exists"
		}
		dir, _ := c.Setting("data_directory")
		if dir == "" {
			dir = in.dataDir
		}
		name := "postmaster.pid"
		if dir != "" {
			name = filepath.Join(dir, name)
		}
		return name + " (" + state + ")", true
	}
	return "", false
}

func replicaHosts(c *Context) string {
	if m := c.Missing("replication"); m != "" {
		return Section("Replica Hosts") + "(" + m + ")\n"
	}
	r := c.Rows("replication")
	if len(r.Rows) == 0 {
		return ""
	}
	t := Table{
		Header: []string{"Application", "Client Address", "State", "Sync", "Replay Lag (bytes)", "Replay Lag (time)", "Write Lag (time)", "Flush Lag (time)"},
		Right:  []bool{false, false, false, false, true},
	}
	hidden := false
	for i := range r.Rows {
		if r.Get(i, "state") == nil {
			hidden = true
		}
		cell := func(col string) string { return Dash(r.Get(i, col)) }
		t.Rows = append(t.Rows, []string{
			cell("application_name"), cell("client_addr"), cell("state"), cell("sync_state"),
			cell("replay_lag_bytes"), cell("replay_lag"), cell("write_lag"), cell("flush_lag"),
		})
	}
	out := Section("Replica Hosts") + t.String()
	if hidden {
		out += "(details " + needsMonitor + ")\n"
	}
	return out
}
