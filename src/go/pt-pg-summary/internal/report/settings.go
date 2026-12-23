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
	"sort"
	"strings"

	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/samples"
)

const (
	needsFileFunctions = "needs superuser or EXECUTE on pg_read_file, pg_stat_file and pg_ls_dir"
	needsServerFiles   = "needs superuser or pg_read_server_files"
)

var noteworthy = []string{
	"max_connections",
	"shared_buffers",
	"effective_cache_size",
	"work_mem",
	"maintenance_work_mem",
	"wal_buffers",
	"max_wal_size",
	"min_wal_size",
	"checkpoint_timeout",
	"checkpoint_completion_target",
	"random_page_cost",
	"effective_io_concurrency",
	"max_worker_processes",
	"max_parallel_workers",
	"max_parallel_workers_per_gather",
	"autovacuum",
	"autovacuum_max_workers",
	"default_statistics_target",
	"shared_preload_libraries",
	"log_min_duration_statement",
	"track_io_timing",
}

var defaultSources = map[string]bool{"default": true, "override": true, "client": true, "session": true}

func lockSummary(c *Context) string {
	out := Section("Lock summary")
	if m := c.Missing("locks"); m != "" {
		return out + "(" + m + ")\n"
	}
	r := c.Rows("locks")
	if len(r.Rows) == 0 {
		return out + "(no locks)\n"
	}
	t := Table{Header: []string{"Mode", "Granted", "Count"}, Right: []bool{false, false, true}}
	for i := range r.Rows {
		t.Rows = append(t.Rows, []string{Dash(r.Get(i, "mode")), Dash(r.Get(i, "granted")), Dash(r.Get(i, "count"))})
	}
	return out + t.String()
}

func noteworthyVariables(c *Context) string {
	out := Section("Noteworthy Variables")
	if m := c.Missing("settings"); m != "" {
		return out + "(" + m + ")\n"
	}
	shown := map[string]bool{}
	for _, name := range noteworthy {
		if v, ok := c.Setting(name); ok {
			out += NameVal(name, v)
			shown[name] = true
		}
	}
	r := c.Rows("settings")
	var rest []int
	for i := range r.Rows {
		name, source := r.Get(i, "name"), r.Get(i, "source")
		if name != nil && !shown[*name] && (source == nil || !defaultSources[*source]) {
			rest = append(rest, i)
		}
	}
	sort.SliceStable(rest, func(a, b int) bool {
		return strings.ToLower(*r.Get(rest[a], "name")) < strings.ToLower(*r.Get(rest[b], "name"))
	})
	for _, i := range rest {
		out += NameVal(*r.Get(i, "name"), Dash(r.Get(i, "value")))
	}
	return out
}

func configurationFile(c *Context) string {
	return Section("Configuration File") + configFiles(c) + commandLine(c)
}

func configFiles(c *Context) string {
	b, ok := c.Raw("config-files")
	if !ok {
		if msg := c.NotLocal(); msg != "" {
			return msg + "\n"
		}
		return "(not collected)\n"
	}
	text := string(b)
	if reason, isErr := strings.CutPrefix(text, "error: "); isErr {
		reason, _, _ = strings.Cut(strings.TrimSpace(reason), "\n")
		return configError(c, reason) + "\n"
	}
	var out strings.Builder
	for _, line := range strings.Split(text, "\n") {
		if path, errText, isHeader := samples.ParseConfigHeader(line); isHeader {
			if errText != "" {
				path += " " + configError(c, errText)
			}
			out.WriteString(NameVal("Config File", path))
			continue
		}
		if line = samples.StripConfigComment(line); line != "" {
			out.WriteString(line + "\n")
		}
	}
	return out.String()
}

func configError(c *Context, msg string) string {
	if reason := privilegeReason(msg); reason != "" {
		if notLocal := c.NotLocal(); notLocal != "" {
			return notLocal
		}
		return "(not readable: " + reason + ")"
	}
	first, _, _ := strings.Cut(msg, "; ")
	return "(not readable: " + strings.TrimPrefix(first, "pq: ") + ")"
}

func privilegeReason(msg string) string {
	switch {
	case strings.Contains(msg, samples.ConfigHidden):
		return needsPgMonitor
	case strings.Contains(msg, "permission denied for function"):
		return needsFileFunctions
	case strings.Contains(msg, "absolute path not allowed"):
		return needsServerFiles
	}
	return ""
}

func commandLine(c *Context) string {
	if c.Missing("settings") != "" {
		return ""
	}
	r := c.Rows("settings")
	out := ""
	for i := range r.Rows {
		if s := r.Get(i, "source"); s != nil && *s == "command line" {
			out += NameVal("Command line", Dash(r.Get(i, "name"))+" = "+Dash(r.Get(i, "value")))
		}
	}
	return out
}
