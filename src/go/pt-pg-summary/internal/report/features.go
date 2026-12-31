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

func count(v *string) int {
	if v == nil {
		return 0
	}
	n, err := strconv.Atoi(*v)
	if err != nil {
		return 0
	}
	return n
}

func yesCount(n int) string {
	if n > 0 {
		return fmt.Sprintf("Yes (%d)", n)
	}
	return "No"
}

func perDBSum(perDB map[string]*samples.Rows, col string) int {
	total := 0
	for _, r := range perDB {
		if r.Error != "" {
			continue
		}
		for i := range r.Rows {
			total += count(r.Get(i, col))
		}
	}
	return total
}

func perDBNotCollected(c *Context, perDB map[string]*samples.Rows) string {
	if perDBMissing(perDB) != "" {
		return ""
	}
	reasons := connectReasons(c)
	for _, db := range failedDBs(perDB) {
		reasons[db] = shortReason(perDB[db].Error)
	}
	var parts []string
	for _, db := range slices.Sorted(maps.Keys(reasons)) {
		parts = append(parts, db+" ("+reasons[db]+")")
	}
	if len(parts) == 0 {
		return ""
	}
	return NameVal("Not collected", strings.Join(parts, ", "))
}

func queueUsage(v *string) (float64, bool) {
	if v == nil {
		return 0, false
	}
	f, err := strconv.ParseFloat(*v, 64)
	return f, err == nil
}

func noteworthyTechnologies(c *Context) string {
	out := Section("Noteworthy Technologies")
	global := c.Rows("features")
	globalMissing := c.Missing("features")
	perDB := c.PerDB("features")
	perDBMissingReason := perDBMissing(perDB)

	globalLine := func(name, col string) string {
		if globalMissing != "" {
			return NameVal(name, "("+globalMissing+")")
		}
		return NameVal(name, yesCount(count(global.Get(0, col))))
	}
	perDBLine := func(name, col string) string {
		if perDBMissingReason != "" {
			return NameVal(name, "("+perDBMissingReason+")")
		}
		return NameVal(name, yesCount(perDBSum(perDB, col)))
	}

	out += globalLine("Prepared transactions", "prepared_xacts")
	out += perDBLine("Temporary tables", "temp_tables")
	if m := c.Missing("notify"); m != "" {
		out += NameVal("LISTEN/NOTIFY", "("+m+")")
	} else {
		r := c.Rows("notify")
		listeners := count(r.Get(0, "listeners"))
		usage, ok := queueUsage(r.Get(0, "queue_usage"))
		value := "Not seen (only the last query of each session is checked)"
		if listeners > 0 || (ok && usage > 0) {
			value = fmt.Sprintf("Yes (last query is LISTEN in %d sessions, queue %.2f%% used)", listeners, usage*100)
		}
		if v := r.Get(0, "can_see_queries"); v != nil && *v == "false" {
			value += " (other sessions " + needsMonitor + ")"
		}
		out += NameVal("LISTEN/NOTIFY", value)
	}
	out += perDBLine("Partitioned tables", "partitioned_tables")
	out += perDBLine("Foreign tables", "foreign_tables")
	out += perDBLine("Publications", "publications")
	out += globalLine("Subscriptions", "subscriptions")
	return out + perDBNotCollected(c, perDB)
}

func keyFeatures(c *Context) string {
	out := Section("Key Features")
	setting := func(label, name string) {
		if v, ok := c.Setting(name); ok {
			out += NameVal(label, v)
		}
	}
	if m := c.Missing("settings"); m != "" {
		out += NameVal("Settings", "("+m+")")
	} else {
		setting("Data checksums", "data_checksums")
		setting("JIT", "jit")
		setting("io_method", "io_method")
	}

	if m := c.Missing("slots"); m != "" {
		out += NameVal("Logical replication slots", "("+m+")")
	} else {
		r := c.Rows("slots")
		logical := 0
		for i := range r.Rows {
			if t := r.Get(i, "slot_type"); t != nil && *t == "logical" {
				logical++
			}
		}
		out += NameVal("Logical replication slots", strconv.Itoa(logical))
	}

	perDB := c.PerDB("features")
	missing := perDBMissing(perDB)
	if missing == "" {
		missing = c.Missing("features")
	}
	if missing != "" {
		out += NameVal("Pub/Sub", "("+missing+")")
	} else {
		out += NameVal("Pub/Sub", fmt.Sprintf("%d publications, %d subscriptions", perDBSum(perDB, "publications"), count(c.Rows("features").Get(0, "subscriptions"))))
	}
	return out + perDBNotCollected(c, perDB)
}
