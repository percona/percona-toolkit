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
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/samples"
)

const topN = 10

type tableRow struct {
	db   string
	name string
	key  int64
	rows *samples.Rows
	i    int
}

func (t tableRow) get(col string) *string {
	return t.rows.Get(t.i, col)
}

func rawInt(v *string) int64 {
	if v == nil {
		return -1
	}
	n, err := strconv.ParseInt(*v, 10, 64)
	if err != nil {
		return -1
	}
	return n
}

func mergeTop(perDB map[string]*samples.Rows, keyCol string) []tableRow {
	var out []tableRow
	for db, r := range perDB {
		if r.Error != "" {
			continue
		}
		for i := range r.Rows {
			out = append(out, tableRow{db: db, name: Dash(r.Get(i, "table_name")), key: rawInt(r.Get(i, keyCol)), rows: r, i: i})
		}
	}
	slices.SortFunc(out, func(a, b tableRow) int {
		if c := cmp.Compare(b.key, a.key); c != 0 {
			return c
		}
		if c := strings.Compare(a.db, b.db); c != 0 {
			return c
		}
		return strings.Compare(a.name, b.name)
	})
	if len(out) > topN {
		out = out[:topN]
	}
	return out
}

func shortTime(v *string) string {
	t, ok := parseServerTime(v)
	if !ok {
		return Dash(v)
	}
	return t.Format("2006-01-02 15:04")
}

func percent(part, whole int64) string {
	if part < 0 || whole <= 0 {
		return "-"
	}
	return fmt.Sprintf("%.1f%%", float64(part)*100/float64(whole))
}

func rawSetting(c *Context, name string) int64 {
	r := c.Rows("settings")
	for i := range r.Rows {
		if n := r.Get(i, "name"); n != nil && *n == name {
			return rawInt(r.Get(i, "setting"))
		}
	}
	return -1
}

func vacuum(c *Context) string {
	out := Section("Vacuum")
	for _, name := range []string{"autovacuum", "autovacuum_max_workers", "autovacuum_naptime", "autovacuum_vacuum_scale_factor", "autovacuum_freeze_max_age"} {
		out += setting(c, name, name, true)
	}
	perDB := c.PerDB("vacuum")
	if m := perDBMissing(perDB); m != "" {
		return out + "(" + m + ")\n"
	}
	freezeMax := rawSetting(c, "autovacuum_freeze_max_age")
	t := Table{
		Header: []string{"Database", "Table", "XID Age", "% of Freeze Max", "Last Vacuum", "Last Analyze"},
		Right:  []bool{false, false, true, true, false, false},
	}
	for _, r := range mergeTop(perDB, "xid_age") {
		t.Rows = append(t.Rows, []string{
			r.db, r.name, Dash(r.get("xid_age")), percent(r.key, freezeMax),
			shortTime(r.get("last_vacuum")), shortTime(r.get("last_analyze")),
		})
	}
	if len(t.Rows) == 0 {
		return out + perDBErrors(perDB, shortReason)
	}
	return out + t.String() + perDBErrors(perDB, shortReason)
}

func bloat(bytes, pct *string) string {
	if bytes == nil {
		return "-"
	}
	if pct == nil {
		return prettySize(bytes)
	}
	return prettySize(bytes) + " (" + *pct + "%)"
}

func topTables(c *Context) string {
	out := Section("Top 10 biggest tables")
	perDB := c.PerDB("top-tables")
	if m := perDBMissing(perDB); m != "" {
		return out + "(" + m + ")\n"
	}
	t := Table{
		Header: []string{"Database", "Table", "Size", "Live", "Dead", "Est. Bloat", "Last Vacuum", "Last Analyze"},
		Right:  []bool{false, false, true, true, true, true, false, false},
	}
	for _, r := range mergeTop(perDB, "total_bytes") {
		t.Rows = append(t.Rows, []string{
			r.db, r.name, prettySize(r.get("total_bytes")), Dash(r.get("live_tuples")), Dash(r.get("dead_tuples")),
			bloat(r.get("bloat_bytes"), r.get("bloat_pct")), shortTime(r.get("last_vacuum")), shortTime(r.get("last_analyze")),
		})
	}
	if len(t.Rows) == 0 {
		return out + "(no user tables)\n" + notConnected(c) + perDBErrors(perDB, shortReason)
	}
	return out + t.String() + perDBErrors(perDB, shortReason)
}

func toast(c *Context) string {
	out := Section("TOAST")
	perDB := c.PerDB("toast")
	if m := perDBMissing(perDB); m != "" {
		return out + "(" + m + ")\n"
	}
	t := Table{
		Header: []string{"Database", "Table", "TOAST Size", "% of Total"},
		Right:  []bool{false, false, true, true},
	}
	for _, r := range mergeTop(perDB, "toast_bytes") {
		t.Rows = append(t.Rows, []string{
			r.db, r.name, prettySize(r.get("toast_bytes")), percent(r.key, rawInt(r.get("total_bytes"))),
		})
	}
	if len(t.Rows) == 0 {
		return out + "(no TOAST data)\n" + notConnected(c) + perDBErrors(perDB, shortReason)
	}
	return out + t.String() + perDBErrors(perDB, shortReason)
}
