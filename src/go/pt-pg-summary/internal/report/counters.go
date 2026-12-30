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
	"math"
	"strconv"

	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/samples"
)

var counterColumns = []struct{ header, column string }{
	{"Numbackends", "numbackends"},
	{"XactCommit", "xact_commit"},
	{"XactRollback", "xact_rollback"},
	{"BlksRead", "blks_read"},
	{"BlksHit", "blks_hit"},
	{"TupReturned", "tup_returned"},
	{"TupFetched", "tup_fetched"},
	{"TupInserted", "tup_inserted"},
	{"TupUpdated", "tup_updated"},
	{"TupDeleted", "tup_deleted"},
	{"Conflicts", "conflicts"},
	{"TempFiles", "temp_files"},
	{"TempBytes", "temp_bytes"},
	{"Deadlocks", "deadlocks"},
}

func countersDiff(c *Context) string {
	title := "Counters diff"
	if s := counterInterval(c); s != "" {
		title += " after " + s
	}
	out := Section(title)
	for _, src := range []string{"stat-database-1", "stat-database-2"} {
		if m := c.Missing(src); m != "" {
			return out + "(" + m + ")\n"
		}
	}
	before, after := c.Rows("stat-database-1"), c.Rows("stat-database-2")

	previous := map[string]int{}
	for i := range before.Rows {
		previous[counterKey(before.Get(i, "datname"))] = i
	}

	reset := ""
	t := Table{Header: []string{"Database"}, Right: []bool{false}}
	for _, col := range counterColumns {
		t.Header = append(t.Header, col.header)
		t.Right = append(t.Right, true)
	}
	for i := range after.Rows {
		name := after.Get(i, "datname")
		j, ok := previous[counterKey(name)]
		if !ok {
			continue
		}
		label := "(shared)"
		if name != nil {
			label = *name
		}
		row, changed, decreased := counterRow(before, j, after, i)
		switch {
		case decreased:
			reset += label + ": statistics were reset between the snapshots\n"
		case changed:
			t.Rows = append(t.Rows, append([]string{label}, row...))
		}
	}
	switch {
	case len(t.Rows) > 0:
		return out + t.String() + reset
	case reset != "":
		return out + reset
	}
	return out + "(no activity)\n"
}

func counterInterval(c *Context) string {
	before, okBefore := sampledAt(c.Rows("stat-database-1"))
	after, okAfter := sampledAt(c.Rows("stat-database-2"))
	secs := 0
	switch sleep, err := strconv.Atoi(c.Internal("sleep")); {
	case okBefore && okAfter && after >= before:
		secs = int(math.Round(after - before))
	case err == nil:
		secs = sleep
	default:
		return ""
	}
	if secs == 1 {
		return "1 second"
	}
	return strconv.Itoa(secs) + " seconds"
}

func sampledAt(r *samples.Rows) (float64, bool) {
	v := r.Get(0, "sampled_at")
	if v == nil {
		return 0, false
	}
	f, err := strconv.ParseFloat(*v, 64)
	return f, err == nil
}

func counterKey(name *string) string {
	if name == nil {
		return "-"
	}
	return "+" + *name
}

func counterRow(before *samples.Rows, j int, after *samples.Rows, i int) ([]string, bool, bool) {
	row := make([]string, 0, len(counterColumns))
	changed, decreased := false, false
	for n, col := range counterColumns {
		now := after.Get(i, col.column)
		if n == 0 {
			row = append(row, Dash(now))
			continue
		}
		delta := "-"
		if a, ok := counterValue(now); ok {
			if b, ok := counterValue(before.Get(j, col.column)); ok {
				delta = strconv.FormatInt(a-b, 10)
				changed = changed || a != b
				decreased = decreased || a < b
			}
		}
		row = append(row, delta)
	}
	return row, changed, decreased
}

func counterValue(v *string) (int64, bool) {
	if v == nil {
		return 0, false
	}
	n, err := strconv.ParseInt(*v, 10, 64)
	return n, err == nil
}
