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
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/samples"
)

type instance struct {
	pid       int
	pidFile   bool
	dataDir   string
	port      int
	socketDir string
}

func localInstances(c *Context) []instance {
	var rows []instance
	for _, key := range c.Keys("postmaster.pid") {
		b, ok := c.Raw(samples.FileName("postmaster.pid", key))
		if !ok {
			continue
		}
		in := instance{}
		pf, parsed := samples.ParsePidFile(b)
		in.pid, _ = strconv.Atoi(key)
		if in.pid == 0 && parsed {
			in.pid = pf.PID
		}
		if parsed {
			in.dataDir, in.port, in.socketDir, in.pidFile = pf.DataDir, pf.Port, pf.SocketDir, true
		} else {
			args := strings.Fields(string(b))
			if d := samples.CmdlineOption(args, "-D"); filepath.IsAbs(d) {
				in.dataDir = d
			}
			in.port, _ = strconv.Atoi(samples.CmdlineOption(args, "-p"))
		}
		rows = append(rows, in)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		switch {
		case (a.port == 0) != (b.port == 0):
			return b.port == 0
		case a.port != b.port:
			return a.port < b.port
		case a.dataDir != b.dataDir:
			return a.dataDir < b.dataDir
		}
		return a.pid < b.pid
	})
	return rows
}

func instances(c *Context) string {
	out := Section("Instances")
	if msg := c.NotLocal(); msg != "" {
		return out + msg + "\n"
	}
	rows := localInstances(c)
	if len(rows) == 0 {
		return out + "(not collected)\n"
	}

	port, _ := strconv.Atoi(c.Internal("port"))
	dataDir, _ := c.Setting("data_directory")
	reported := reportedInstance(rows, port, dataDir)

	t := Table{
		Header: []string{"Port", "Data Directory", "Socket Dir", "PID"},
		Right:  []bool{true},
	}
	orDash := func(v string) string {
		if v == "" {
			return "-"
		}
		return v
	}
	for i, in := range rows {
		p, pid := "-", "-"
		if in.port != 0 {
			p = strconv.Itoa(in.port)
		}
		if in.pid != 0 {
			pid = strconv.Itoa(in.pid)
		}
		if i == reported {
			pid += " *"
		}
		t.Rows = append(t.Rows, []string{p, orDash(in.dataDir), orDash(in.socketDir), pid})
	}
	return out + t.String()
}

func reportedInstance(rows []instance, port int, dataDir string) int {
	found, n := -1, 0
	for i, in := range rows {
		dirKnown := dataDir != "" && in.dataDir != ""
		dirMatch := dirKnown && sameDir(in.dataDir, dataDir)
		portKnown := port != 0 && in.port != 0
		portMatch := portKnown && in.port == port
		switch {
		case dirKnown && !dirMatch, portKnown && !portMatch, !dirMatch && !portMatch:
			continue
		case dirMatch && portMatch && in.pidFile:
			return i
		}
		found, n = i, n+1
	}
	if n != 1 {
		return -1
	}
	return found
}

func sameDir(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b)
}

var versionRE = regexp.MustCompile(`\(PostgreSQL\)\s+(\d[\w.]*)`)

func postgresExecutable(c *Context) string {
	out := Section("PostgreSQL Executable")
	if msg := c.NotLocal(); msg != "" {
		return out + msg + "\n"
	}
	b, ok := c.Raw("executable")
	if !ok {
		return out + "(not collected)\n"
	}
	path, rest, _ := strings.Cut(string(b), "\n")
	version := "(not collected)"
	if m := versionRE.FindStringSubmatch(rest); m != nil {
		version = m[1]
	} else if line, _, _ := strings.Cut(strings.TrimSpace(rest), "\n"); line != "" {
		version = line
	}
	return out + NameVal("Path to executable", strings.TrimSpace(path)) + NameVal("Version", version)
}
