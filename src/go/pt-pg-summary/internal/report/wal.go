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
	"regexp"
	"strconv"
)

func wal(c *Context) string {
	out := Section("WAL")
	if m := c.Missing("wal-files"); m != "" {
		out += NameVal("WAL files", "("+m+")") + NameVal("Total Size", "("+m+")")
	} else {
		r := c.Rows("wal-files")
		out += NameVal("WAL files", Dash(r.Get(0, "files"))) + NameVal("Total Size", prettySize(r.Get(0, "total_bytes")))
	}
	out += setting(c, "wal_level", "wal_level", true)
	out += setting(c, "archive_mode", "archive_mode", true)
	out += NameVal("Archiver", archiver(c))
	out += setting(c, "synchronous_commit", "synchronous_commit", true)
	out += setting(c, "summarize_wal", "summarize_wal", false)
	out += setting(c, "max_wal_senders", "max_wal_senders", true)
	return out + slotTable(c)
}

func setting(c *Context, label, name string, always bool) string {
	if m := c.Missing("settings"); m != "" {
		if !always {
			return ""
		}
		return NameVal(label, "("+m+")")
	}
	v, ok := c.Setting(name)
	if !ok {
		if !always {
			return ""
		}
		v = "-"
	}
	return NameVal(label, v)
}

func archiver(c *Context) string {
	if m := c.Missing("archiver"); m != "" {
		return "(" + m + ")"
	}
	r := c.Rows("archiver")
	return strconv.Itoa(count(r.Get(0, "archived_count"))) + " archived, " + strconv.Itoa(count(r.Get(0, "failed_count"))) + " failed"
}

func slotTable(c *Context) string {
	if m := c.Missing("slots"); m != "" {
		return NameVal("Replication slots", "("+m+")")
	}
	r := c.Rows("slots")
	if len(r.Rows) == 0 {
		return ""
	}
	t := Table{Header: []string{"Slot", "Type", "Active", "Retained WAL"}, Right: []bool{false, false, false, true}}
	for i := range r.Rows {
		t.Rows = append(t.Rows, []string{Dash(r.Get(i, "slot_name")), Dash(r.Get(i, "slot_type")), Dash(r.Get(i, "active")), prettySize(r.Get(i, "retained_bytes"))})
	}
	return t.String()
}

var thpRE = regexp.MustCompile(`\[(\w+)\]`)

func memoryManagement(c *Context) string {
	out := Section("Memory management")
	out += setting(c, "shared_buffers", "shared_buffers", true)
	if m := c.Missing("settings"); m == "" {
		if v, ok := c.Setting("shared_memory_size"); ok {
			out += NameVal("Shared memory size", v)
		}
	}
	out += setting(c, "huge_pages", "huge_pages", true)
	out += setting(c, "huge_pages_status", "huge_pages_status", false)
	return out + NameVal("Transparent Huge Pages", thp(c))
}

func thp(c *Context) string {
	if msg := c.NotLocal(); msg != "" {
		return msg
	}
	b, ok := c.Raw("thp")
	if !ok {
		return "(not collected)"
	}
	if m := thpRE.FindSubmatch(b); m != nil {
		return string(m[1])
	}
	return "(not collected)"
}
