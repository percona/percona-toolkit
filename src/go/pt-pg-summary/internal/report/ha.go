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
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/samples"
)

type patroniMember struct {
	Name  string `json:"name"`
	Host  string `json:"host"`
	Role  string `json:"role"`
	State string `json:"state"`
	Lag   any    `json:"lag"`
}

type patroniCluster struct {
	Scope   string          `json:"scope"`
	Members []patroniMember `json:"members"`
}

func highAvailability(c *Context) string {
	out := Section("HA")
	patroni, found := patroniSection(c)
	repmgr := repmgrSection(c)
	leftOut := databasesLeftOut(c)
	if repmgr == "" && leftOut && repmgrd(c) == "repmgrd running" {
		repmgr = NameVal("repmgr", "repmgrd running (its database is not in the report)")
	}
	out += patroni + repmgr
	if found || repmgr != "" {
		return out
	}
	out += "None detected\n"
	if leftOut {
		out += NameVal("repmgr", "(not collected in some databases)")
	}
	if msg := c.NotLocal(); msg != "" {
		out += NameVal("Patroni", msg)
	} else if m := c.Missing("processes"); m != "" {
		out += NameVal("Patroni", "("+m+")")
	}
	return out
}

func patroniSection(c *Context) (string, bool) {
	b, ok := c.Raw("patroni")
	if !ok {
		return "", false
	}
	if rest, isErr := strings.CutPrefix(string(b), "error: "); isErr {
		line, _, _ := strings.Cut(strings.TrimSpace(rest), "\n")
		return NameVal("Patroni", "("+line+")"), true
	}
	var cl patroniCluster
	if err := json.NewDecoder(bytes.NewReader(b)).Decode(&cl); err != nil {
		return NameVal("Patroni", "(cannot parse the /cluster response)"), true
	}
	scope := cl.Scope
	if scope == "" {
		scope = "-"
	}
	out := NameVal("Patroni", "cluster "+scope)
	t := Table{Header: []string{"Member", "Host", "Role", "State", "Lag (bytes)"}, Right: []bool{false, false, false, false, true}}
	for _, m := range cl.Members {
		t.Rows = append(t.Rows, []string{orDash(m.Name), orDash(m.Host), orDash(m.Role), orDash(m.State), lagText(m.Lag)})
	}
	if len(t.Rows) > 0 {
		out += t.String()
	}
	return out, true
}

func lagText(v any) string {
	switch x := v.(type) {
	case nil:
		return "-"
	case string:
		return orDash(x)
	case float64:
		return fmt.Sprintf("%.0f", x)
	}
	return fmt.Sprint(v)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func repmgrSection(c *Context) string {
	perDB := c.PerDB("repmgr")
	var names []string
	for name, r := range perDB {
		if r.Error == "" && len(r.Rows) > 0 {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return repmgrUnreadable(perDB)
	}
	sort.Strings(names)
	r := perDB[names[0]]
	out := NameVal("repmgr", fmt.Sprintf("%d nodes, %s", len(r.Rows), repmgrd(c)))
	nodes := map[string]string{}
	for i := range r.Rows {
		nodes[Dash(r.Get(i, "node_id"))] = Dash(r.Get(i, "node_name"))
	}
	t := Table{Header: []string{"Node", "Type", "Upstream", "Active"}}
	for i := range r.Rows {
		upstream := Dash(r.Get(i, "upstream_node_id"))
		if name, ok := nodes[upstream]; ok {
			upstream = name
		}
		t.Rows = append(t.Rows, []string{Dash(r.Get(i, "node_name")), Dash(r.Get(i, "type")), upstream, Dash(r.Get(i, "active"))})
	}
	return out + t.String() + perDBErrors(perDB, repmgrReason)
}

const repmgrNoAccess = "needs superuser, or USAGE on schema repmgr and SELECT on repmgr.nodes"

func repmgrUnreadable(perDB map[string]*samples.Rows) string {
	var dbs []string
	for name, r := range perDB {
		if r.Error != "" {
			dbs = append(dbs, name)
		}
	}
	if len(dbs) == 0 {
		return ""
	}
	sort.Strings(dbs)
	return NameVal("repmgr", "(not readable: "+repmgrReason(perDB[dbs[0]].Error)+")")
}

func repmgrReason(msg string) string {
	if lacksPrivilege(msg) {
		return repmgrNoAccess
	}
	return shortReason(msg)
}

func databasesLeftOut(c *Context) bool {
	reported := c.Keys("extensions")
	r := c.Rows("databases")
	for i := range r.Rows {
		if Dash(r.Get(i, "datistemplate")) != "true" && Dash(r.Get(i, "datallowconn")) != "false" && !slices.Contains(reported, Dash(r.Get(i, "datname"))) {
			return true
		}
	}
	return c.Missing("databases") != ""
}

func repmgrd(c *Context) string {
	if msg := c.NotLocal(); msg != "" {
		return "repmgrd unknown " + msg
	}
	if c.Missing("processes") != "" {
		return "repmgrd unknown (processes not collected)"
	}
	r := c.Rows("processes")
	for i := range r.Rows {
		if cmd := r.Get(i, "cmdline"); cmd != nil && isProcess(*cmd, "repmgrd") {
			return "repmgrd running"
		}
	}
	return "repmgrd not running"
}

func isProcess(cmdline, name string) bool {
	for i, f := range strings.Fields(cmdline) {
		if i > 1 {
			break
		}
		if f == name || strings.HasSuffix(f, "/"+name) {
			return true
		}
	}
	return false
}
