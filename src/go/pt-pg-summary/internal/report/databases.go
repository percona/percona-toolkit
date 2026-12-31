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
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/samples"
)

func prettySize(v *string) string {
	if v == nil {
		return "-"
	}
	size, err := strconv.ParseInt(*v, 10, 64)
	if err != nil {
		return *v
	}
	const limit = 10 * 1024
	abs := func(x int64) int64 {
		if x < 0 {
			return -x
		}
		return x
	}
	half := func(x int64) int64 {
		if x < 0 {
			return (x - 1) / 2
		}
		return (x + 1) / 2
	}
	if abs(size) < limit {
		return fmt.Sprintf("%d bytes", size)
	}
	size >>= 9
	for _, unit := range []string{"kB", "MB", "GB"} {
		if abs(size) < limit*2-1 {
			return fmt.Sprintf("%d %s", half(size), unit)
		}
		size >>= 10
	}
	return fmt.Sprintf("%d TB", half(size))
}

func collation(r *samples.Rows, i int) string {
	provider, locale := r.Get(i, "datlocprovider"), r.Get(i, "datlocale")
	if provider != nil && locale != nil {
		switch *provider {
		case "i":
			return "icu: " + *locale
		case "b":
			return "builtin: " + *locale
		}
	}
	return Dash(r.Get(i, "datcollate"))
}

func connectReasons(c *Context) map[string]string {
	closed := map[string]bool{}
	r := c.Rows("databases")
	for i := range r.Rows {
		closed[Dash(r.Get(i, "datname"))] = Dash(r.Get(i, "datallowconn")) == "false"
	}
	reasons := map[string]string{}
	for db, r := range c.PerDB("connect") {
		switch {
		case closed[db]:
			reasons[db] = "connections not allowed"
		case lacksPrivilege(r.Error):
			reasons[db] = "needs CONNECT on the database"
		default:
			reasons[db] = shortReason(r.Error)
		}
	}
	return reasons
}

func notConnected(c *Context) string {
	reasons := connectReasons(c)
	out := ""
	for _, db := range slices.Sorted(maps.Keys(reasons)) {
		out += db + ": not connected: " + reasons[db] + "\n"
	}
	return out
}

func databases(c *Context) string {
	out := Section("Databases")
	if m := c.Missing("databases"); m != "" {
		return out + "(" + m + ")\n" + notConnected(c)
	}
	r := c.Rows("databases")
	t := Table{
		Header: []string{"Name", "Size", "Age", "Encoding", "Collation", "Connections"},
		Right:  []bool{false, true, true, false, false, true},
	}
	note := ""
	for i := range r.Rows {
		if r.Get(i, "size_bytes") == nil {
			note = "(sizes not readable: needs CONNECT, pg_monitor or superuser)\n"
		}
		t.Rows = append(t.Rows, []string{
			Dash(r.Get(i, "datname")), prettySize(r.Get(i, "size_bytes")), Dash(r.Get(i, "age")),
			Dash(r.Get(i, "encoding")), collation(r, i), Dash(r.Get(i, "connections")),
		})
	}
	slices.SortFunc(t.Rows, func(a, b []string) int { return strings.Compare(a[0], b[0]) })
	return out + t.String() + note + notConnected(c)
}

func tablespaces(c *Context) string {
	out := Section("Tablespaces")
	if m := c.Missing("tablespaces"); m != "" {
		return out + "(" + m + ")\n"
	}
	r := c.Rows("tablespaces")
	t := Table{
		Header: []string{"Name", "Owner", "Location", "Size"},
		Right:  []bool{false, false, false, true},
	}
	note, failed := "", ""
	for i := range r.Rows {
		location := Dash(r.Get(i, "location"))
		if location == "" {
			location = "-"
		}
		if readable := Dash(r.Get(i, "size_readable")); readable == "false" {
			note = "(sizes " + needsMonitor + ")\n"
		} else if readable == "true" && r.Get(i, "size_bytes") == nil {
			failed += Dash(r.Get(i, "spcname")) + ": not readable: cannot open the directory\n"
		}
		t.Rows = append(t.Rows, []string{
			Dash(r.Get(i, "spcname")), Dash(r.Get(i, "owner")), location, prettySize(r.Get(i, "size_bytes")),
		})
	}
	return out + t.String() + note + failed
}

func extensions(c *Context) string {
	out := Section("Extensions")
	perDB := c.PerDB("extensions")
	if m := perDBMissing(perDB); m != "" {
		return out + "(" + m + ")\n"
	}
	names := make([]string, 0, len(perDB))
	for db := range perDB {
		names = append(names, db)
	}
	slices.Sort(names)
	t := Table{Header: []string{"Database", "Name", "Installed", "Default", "Note"}}
	for _, db := range names {
		r := perDB[db]
		if r.Error != "" {
			continue
		}
		var rows [][]string
		other := false
		for i := range r.Rows {
			name, installed, def := r.Get(i, "extname"), r.Get(i, "extversion"), r.Get(i, "default_version")
			if name != nil && *name != "plpgsql" {
				other = true
			}
			note := ""
			if installed != nil && def != nil && *installed != *def {
				note = "update available"
			}
			rows = append(rows, []string{db, Dash(name), Dash(installed), Dash(def), note})
		}
		if !other {
			continue
		}
		slices.SortStableFunc(rows, func(a, b []string) int { return strings.Compare(a[1], b[1]) })
		t.Rows = append(t.Rows, rows...)
	}
	if len(t.Rows) == 0 {
		return out + "(no extensions besides plpgsql)\n" + notConnected(c) + perDBErrors(perDB, shortReason)
	}
	return out + t.String() + perDBErrors(perDB, shortReason)
}
