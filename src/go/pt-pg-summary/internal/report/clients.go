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
	"slices"
	"strconv"
	"strings"
)

type counted struct {
	key   []string
	count int
}

func countRows(keys [][]string) []counted {
	index := map[string]int{}
	var out []counted
	for _, k := range keys {
		id := strings.Join(k, "\x00")
		i, ok := index[id]
		if !ok {
			i = len(out)
			index[id] = i
			out = append(out, counted{key: k})
		}
		out[i].count++
	}
	slices.SortFunc(out, func(a, b counted) int {
		if a.count != b.count {
			return b.count - a.count
		}
		return slices.Compare(a.key, b.key)
	})
	return out
}

func countTable(header []string, keys [][]string) string {
	t := Table{Header: append(slices.Clone(header), "Count"), Right: make([]bool, len(header)+1)}
	t.Right[len(header)] = true
	for _, e := range countRows(keys) {
		t.Rows = append(t.Rows, append(slices.Clone(e.key), strconv.Itoa(e.count)))
	}
	return t.String()
}

func connectedClients(c *Context) string {
	out := Section("Connected clients")
	if m := c.Missing("activity"); m != "" {
		return out + "(" + m + ")\n"
	}
	r := c.Rows("activity")
	var keys [][]string
	hidden := false
	for i := range r.Rows {
		bt := r.Get(i, "backend_type")
		if bt == nil {
			hidden = true
			continue
		}
		if *bt != "client backend" {
			continue
		}
		keys = append(keys, []string{
			Dash(r.Get(i, "usename")), Dash(r.Get(i, "datname")),
			Dash(r.Get(i, "client_addr")), Dash(r.Get(i, "state")),
		})
	}
	if len(keys) > 0 {
		out += countTable([]string{"User Name", "Database", "Client Address", "State"}, keys)
	}
	if hidden {
		out += "(other sessions " + needsMonitor + ")\n"
	}
	return out
}

func waitEvents(c *Context) string {
	out := Section("Wait events")
	if m := c.Missing("activity"); m != "" {
		return out + "(" + m + ")\n"
	}
	r := c.Rows("activity")
	var cluster, perDB [][]string
	note := ""
	for i := range r.Rows {
		if r.Get(i, "backend_type") == nil {
			note = "(other sessions " + needsMonitor + ")\n"
			continue
		}
		typ, ev := r.Get(i, "wait_event_type"), r.Get(i, "wait_event")
		if typ == nil && ev == nil {
			if s := r.Get(i, "state"); s == nil || *s != "active" {
				continue
			}
			typ = new(string)
			*typ = "(on CPU)"
		}
		row := []string{Dash(typ), Dash(ev)}
		cluster = append(cluster, row)
		if db := r.Get(i, "datname"); db != nil {
			perDB = append(perDB, append([]string{*db}, row...))
		}
	}
	if len(cluster) == 0 {
		return out + "(no waiting sessions)\n" + note
	}
	out += countTable([]string{"Wait Event Type", "Wait Event"}, cluster)
	if len(perDB) > 0 {
		out += "\n" + countTable([]string{"Database", "Wait Event Type", "Wait Event"}, perDB)
	}
	return out + note
}
