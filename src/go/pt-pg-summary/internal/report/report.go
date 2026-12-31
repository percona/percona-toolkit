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
	"errors"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/samples"
)

var sections = []func(*Context) string{
	title,
	instances,
	postgresExecutable,
	reportOnPort,
	replicaHosts,
	connectedClients,
	waitEvents,
	countersDiff,
	databases,
	tablespaces,
	extensions,
	noteworthyTechnologies,
	keyFeatures,
	security,
	encryption,
	wal,
	highAvailability,
	vacuum,
	topTables,
	toast,
	lockSummary,
	noteworthyVariables,
	configurationFile,
	memoryManagement,
	theEnd,
}

func Render(w io.Writer, dir *samples.Dir) error {
	c := &Context{dir: dir, rows: map[string]loaded{}}
	var b strings.Builder
	for _, section := range sections {
		b.WriteString(section(c))
	}
	_, err := io.WriteString(w, b.String())
	return err
}

type loaded struct {
	rows   *samples.Rows
	absent bool
}

type Context struct {
	dir      *samples.Dir
	rows     map[string]loaded
	settings map[string]string
	internal map[string]string
}

func (c *Context) load(source string) loaded {
	if l, ok := c.rows[source]; ok {
		return l
	}
	r, err := c.dir.ReadRows(source)
	l := loaded{rows: r}
	if err != nil {
		l = loaded{rows: &samples.Rows{}, absent: errors.Is(err, os.ErrNotExist)}
		if !l.absent {
			l.rows.Error = err.Error()
		}
	}
	c.rows[source] = l
	return l
}

func (c *Context) Rows(source string) *samples.Rows {
	return c.load(source).rows
}

func (c *Context) Raw(source string) ([]byte, bool) {
	b, err := c.dir.ReadRaw(source)
	if err != nil {
		return nil, false
	}
	return b, true
}

func (c *Context) Keys(source string) []string {
	keys, err := c.dir.Keys(source)
	if err != nil {
		return nil
	}
	return keys
}

func (c *Context) PerDB(source string) map[string]*samples.Rows {
	m, err := c.dir.PerDB(source)
	if err != nil {
		return map[string]*samples.Rows{}
	}
	return m
}

func (c *Context) Setting(name string) (string, bool) {
	if c.settings == nil {
		c.settings = map[string]string{}
		r := c.Rows("settings")
		for i := range r.Rows {
			n, v := r.Get(i, "name"), r.Get(i, "value")
			if n != nil && v != nil {
				c.settings[*n] = *v
			}
		}
	}
	v, ok := c.settings[name]
	return v, ok
}

func (c *Context) Internal(key string) string {
	if c.internal == nil {
		m, err := c.dir.ReadInternal()
		if err != nil {
			m = map[string]string{}
		}
		c.internal = m
	}
	return c.internal[key]
}

func (c *Context) NotLocal() string {
	switch c.Internal("locality") {
	case "local":
		return ""
	case "remote":
		return "(server is not local)"
	}
	return "(cannot tell whether the server is local: run on the database host as the postgres OS user or root)"
}

func failedDBs(perDB map[string]*samples.Rows) []string {
	var dbs []string
	for db, r := range perDB {
		if r.Error != "" {
			dbs = append(dbs, db)
		}
	}
	slices.Sort(dbs)
	return dbs
}

func perDBMissing(perDB map[string]*samples.Rows) string {
	if len(perDB) == 0 {
		return "not collected"
	}
	failed := failedDBs(perDB)
	if len(failed) < len(perDB) {
		return ""
	}
	return "not readable: " + shortReason(perDB[failed[0]].Error)
}

func perDBErrors(perDB map[string]*samples.Rows, reason func(string) string) string {
	out := ""
	for _, db := range failedDBs(perDB) {
		out += db + ": not readable: " + reason(perDB[db].Error) + "\n"
	}
	return out
}

func (c *Context) Missing(source string) string {
	l := c.load(source)
	switch {
	case l.absent:
		return "not collected"
	case l.rows.Error != "":
		return "not readable: " + shortReason(l.rows.Error)
	}
	return ""
}

const needsPgMonitor = "needs pg_monitor or superuser"

func lacksPrivilege(msg string) bool {
	_, msg, fromServer := strings.Cut(msg, "pq: ")
	return fromServer && strings.Contains(msg, "(42501)") && (!strings.Contains(msg, ": ") || strings.Contains(msg, `" (42501)`))
}

func shortReason(msg string) string {
	switch {
	case lacksPrivilege(msg):
		return needsPgMonitor
	case strings.Contains(msg, "(55P03)"):
		return "a table is locked by another session"
	case strings.Contains(msg, "(57014)"):
		return samples.SlowQuery + " or was cancelled"
	}
	msg = strings.TrimPrefix(msg, "pq: ")
	if i := strings.IndexByte(msg, '\n'); i >= 0 {
		msg = msg[:i]
	}
	return msg
}
