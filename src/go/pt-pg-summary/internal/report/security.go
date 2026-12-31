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

	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/samples"
)

const needsSuperuser = "needs superuser"

func security(c *Context) string {
	out := Section("Security")
	out += NameVal("Users", users(c))
	for _, s := range []struct{ label, name string }{{"password_encryption", "password_encryption"}, {"SSL", "ssl"}} {
		if m := c.Missing("settings"); m != "" {
			out += NameVal(s.label, "("+m+")")
			continue
		}
		v, ok := c.Setting(s.name)
		if !ok {
			v = "-"
		}
		out += NameVal(s.label, v)
	}
	out += NameVal("hba_file", hba(c))
	return out
}

func users(c *Context) string {
	if m := c.Missing("roles"); m != "" {
		return "(" + m + ")"
	}
	r := c.Rows("roles")
	out := strconv.Itoa(count(r.Get(0, "login_roles"))) + " login roles, " + strconv.Itoa(count(r.Get(0, "superusers"))) + " superuser"
	if m := superuserReason(c.Missing("role-passwords")); m != "" {
		return out + " (password kinds " + m + ")"
	}
	p := c.Rows("role-passwords")
	return out + ", " + strconv.Itoa(count(p.Get(0, "no_password"))) + " w/o pw, " +
		strconv.Itoa(count(p.Get(0, "md5_password"))) + " md5 pw, " +
		strconv.Itoa(count(p.Get(0, "scram_password"))) + " scram pw"
}

func superuserReason(m string) string {
	return strings.Replace(m, needsPgMonitor, needsSuperuser, 1)
}

func hba(c *Context) string {
	if m := superuserReason(c.Missing("hba")); m != "" {
		return "(" + m + ")"
	}
	r := c.Rows("hba")
	out := strconv.Itoa(count(r.Get(0, "rules"))) + " rules"
	if m := r.Get(0, "methods"); m != nil && *m != "" {
		out += " (" + *m + ")"
	}
	if n := count(r.Get(0, "errors")); n > 0 {
		out += ", " + strconv.Itoa(n) + " with errors"
	}
	return out
}

func encryption(c *Context) string {
	out := Section("Encryption")
	exts := c.PerDB("extensions")
	versions := map[string]string{}
	for db, r := range exts {
		if r.Error != "" {
			continue
		}
		for i := range r.Rows {
			if n := r.Get(i, "extname"); n != nil && *n == "pg_tde" {
				versions[db] = Dash(r.Get(i, "extversion"))
			}
		}
	}
	tde := c.PerDB("tde")
	encrypted := map[string]int{}
	for db, r := range tde {
		if r.Error == "" {
			encrypted[db] = count(r.Get(0, "encrypted_relations"))
		}
	}
	preload, visible := c.Setting("shared_preload_libraries")
	preloaded, state := false, "no"
	if !visible {
		state = "(" + settingsReason(c) + ")"
	}
	for _, lib := range strings.Split(preload, ",") {
		if strings.Trim(strings.TrimSpace(lib), `"`) == "pg_tde" {
			preloaded, state = true, "yes"
		}
	}
	used := false
	for _, n := range encrypted {
		used = used || n > 0
	}
	failed := map[string]*samples.Rows{}
	for _, src := range []map[string]*samples.Rows{exts, tde} {
		for _, db := range failedDBs(src) {
			if failed[db] == nil {
				failed[db] = src[db]
			}
		}
	}
	if len(versions) == 0 && !preloaded && !used {
		if m := perDBMissing(exts); m != "" {
			return out + "(" + m + ")\n"
		}
		out += "pg_tde not installed\n"
		if !visible {
			out += NameVal("pg_tde preload", state)
		}
		return out + notConnected(c) + perDBErrors(failed, shortReason)
	}

	out += NameVal("pg_tde preload", state)
	if v, ok := c.Setting("pg_tde.wal_encrypt"); ok {
		out += NameVal("WAL encryption", v)
	}
	missing := perDBMissing(tde)
	var dbs []string
	for db := range versions {
		dbs = append(dbs, db)
	}
	for db, n := range encrypted {
		if _, ok := versions[db]; !ok && n > 0 {
			dbs = append(dbs, db)
		}
	}
	slices.Sort(dbs)
	t := Table{Header: []string{"Database", "pg_tde", "Encrypted relations"}, Right: []bool{false, false, true}}
	for _, db := range dbs {
		v, ok := versions[db]
		if !ok {
			v = "-"
		}
		cell := "-"
		if missing != "" {
			cell = "(" + missing + ")"
		}
		if r, ok := tde[db]; ok && r.Error == "" {
			cell = strconv.Itoa(encrypted[db])
		} else if r != nil && r.Error != "" {
			cell = "(not readable: " + shortReason(r.Error) + ")"
		}
		t.Rows = append(t.Rows, []string{db, v, cell})
		delete(failed, db)
	}
	if len(t.Rows) > 0 {
		out += t.String()
	}
	return out + notConnected(c) + perDBErrors(failed, shortReason)
}
