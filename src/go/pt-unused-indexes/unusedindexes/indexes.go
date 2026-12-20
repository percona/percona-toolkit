// This program is copyright 2026 Percona LLC and/or its affiliates.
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

package unusedindexes

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// SystemSchemas are never checked.
var SystemSchemas = []string{"information_schema", "mysql", "performance_schema", "sys"}

func isSystemSchema(s string) bool {
	for _, x := range SystemSchemas {
		if strings.EqualFold(s, x) {
			return true
		}
	}
	return false
}

// Key names an index.
type Key struct{ Schema, Table, Index string }

func (k Key) String() string {
	return quoteName(k.Schema) + "." + quoteName(k.Table) + " " + quoteName(k.Index)
}

// CheckInstrumentation returns the reasons index usage statistics cannot be trusted on a server. If the table I/O
// instrument or the global consumer is off, or a schema is excluded in setup_objects, its indexes look unused
// even when queries use them.
func CheckInstrumentation(ctx context.Context, db Queryer) []string {
	var problems []string
	rows, err := queryMaps(ctx, db, "SELECT @@performance_schema AS ps")
	if err != nil {
		return []string{"cannot read @@performance_schema: " + err.Error()}
	}
	if len(rows) == 0 || (rows[0]["ps"] != "1" && !strings.EqualFold(rows[0]["ps"], "ON")) {
		return []string{"performance_schema is OFF, so index usage is not recorded (set performance_schema=ON and restart)"}
	}
	checks := []struct{ query, what string }{
		{"SELECT ENABLED AS enabled FROM performance_schema.setup_instruments WHERE NAME = 'wait/io/table/sql/handler'",
			"the instrument wait/io/table/sql/handler is disabled"},
		{"SELECT ENABLED AS enabled FROM performance_schema.setup_consumers WHERE NAME = 'global_instrumentation'",
			"the consumer global_instrumentation is disabled"},
	}
	for _, c := range checks {
		rows, err := queryMaps(ctx, db, c.query)
		if err != nil {
			problems = append(problems, "cannot read performance_schema setup: "+err.Error())
			continue
		}
		if len(rows) == 0 || !strings.EqualFold(rows[0]["enabled"], "YES") {
			problems = append(problems, c.what+", so index usage is not recorded")
		}
	}
	rows, err = queryMaps(ctx, db, "SELECT OBJECT_SCHEMA AS s, OBJECT_NAME AS t FROM performance_schema.setup_objects "+
		"WHERE OBJECT_TYPE = 'TABLE' AND ENABLED = 'NO'")
	if err == nil {
		for _, r := range rows {
			if !isSystemSchema(r["s"]) {
				problems = append(problems, fmt.Sprintf("performance_schema.setup_objects disables tables %s.%s, so their index usage is not recorded", r["s"], r["t"]))
			}
		}
	}
	return problems
}

// unusedQuery lists the indexes with no recorded use since the server started, except the ones that back a
// foreign key, on either the referencing table or the referenced one. MySQL needs those indexes for the
// constraint, so they are not candidates even when no query reads them.
const unusedQuery = `SELECT ui.object_schema, ui.object_name, ui.index_name
FROM sys.schema_unused_indexes ui
WHERE ui.object_schema NOT IN ('information_schema', 'mysql', 'performance_schema', 'sys')
  AND NOT EXISTS (
    SELECT 1
    FROM information_schema.KEY_COLUMN_USAGE kcu
    JOIN information_schema.STATISTICS s
      ON s.TABLE_SCHEMA = ui.object_schema
     AND s.TABLE_NAME   = ui.object_name
     AND s.INDEX_NAME   = ui.index_name
     AND s.SEQ_IN_INDEX = 1
    WHERE kcu.REFERENCED_TABLE_NAME IS NOT NULL
      AND ((kcu.TABLE_SCHEMA = s.TABLE_SCHEMA AND kcu.TABLE_NAME = s.TABLE_NAME AND kcu.COLUMN_NAME = s.COLUMN_NAME)
        OR (kcu.REFERENCED_TABLE_SCHEMA = s.TABLE_SCHEMA AND kcu.REFERENCED_TABLE_NAME = s.TABLE_NAME
            AND kcu.REFERENCED_COLUMN_NAME = s.COLUMN_NAME))
  )`

// UnusedIndexes returns the unused indexes of one server.
func UnusedIndexes(ctx context.Context, db Queryer) (map[Key]bool, error) {
	rows, err := queryMaps(ctx, db, unusedQuery)
	if err != nil {
		return nil, fmt.Errorf("query sys.schema_unused_indexes: %w", err)
	}
	out := make(map[Key]bool, len(rows))
	for _, r := range rows {
		out[Key{r["object_schema"], r["object_name"], r["index_name"]}] = true
	}
	return out, nil
}

// Filter selects schemas and tables, like the --databases/--tables options of pt-duplicate-key-checker. Tables
// may be given as table or schema.table. Empty lists select everything.
type Filter struct {
	Databases, IgnoreDatabases, Tables, IgnoreTables []string
}

func matchTable(list []string, schema, table string) bool {
	for _, t := range list {
		if strings.Contains(t, ".") {
			if strings.EqualFold(t, schema+"."+table) {
				return true
			}
		} else if strings.EqualFold(t, table) {
			return true
		}
	}
	return false
}

func matchName(list []string, name string) bool {
	for _, x := range list {
		if strings.EqualFold(x, name) {
			return true
		}
	}
	return false
}

// Match tells whether the filter selects the index's table.
func (f Filter) Match(k Key) bool {
	if isSystemSchema(k.Schema) || matchName(f.IgnoreDatabases, k.Schema) || matchTable(f.IgnoreTables, k.Schema, k.Table) {
		return false
	}
	if len(f.Databases) > 0 && !matchName(f.Databases, k.Schema) {
		return false
	}
	return len(f.Tables) == 0 || matchTable(f.Tables, k.Schema, k.Table)
}

// Apply removes the indexes the filter does not select.
func (f Filter) Apply(set map[Key]bool) map[Key]bool {
	out := make(map[Key]bool, len(set))
	for k := range set {
		if f.Match(k) {
			out[k] = true
		}
	}
	return out
}

// Intersect returns the keys present in every set, sorted. No sets means no keys.
func Intersect(sets []map[Key]bool) []Key {
	if len(sets) == 0 {
		return nil
	}
	var out []Key
	for k := range sets[0] {
		in := true
		for _, s := range sets[1:] {
			if !s[k] {
				in = false
				break
			}
		}
		if in {
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Schema != b.Schema {
			return a.Schema < b.Schema
		}
		if a.Table != b.Table {
			return a.Table < b.Table
		}
		return a.Index < b.Index
	})
	return out
}

// Index describes an index on the primary.
type Index struct {
	Key
	Columns []string // SQL key parts, e.g. `name`(10), `created_at` DESC, (lower(`email`))
	Unique  bool
	Type    string // BTREE, FULLTEXT, SPATIAL, HASH
	// Visible is false for an index that is already invisible (MySQL) or ignored (MariaDB).
	Visible bool
	// Missing is true when the index no longer exists on the primary.
	Missing bool
}

// Describe reads the definition of the given indexes from the primary's information_schema.STATISTICS.
func Describe(ctx context.Context, db Queryer, keys []Key) ([]Index, error) {
	tables := map[[2]string]bool{}
	for _, k := range keys {
		tables[[2]string{k.Schema, k.Table}] = true
	}
	type part struct {
		seq int
		sql string
	}
	defs := map[Key]*Index{}
	parts := map[Key][]part{}
	for t := range tables {
		rows, err := queryMaps(ctx, db, "SELECT * FROM information_schema.STATISTICS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?", t[0], t[1])
		if err != nil {
			return nil, fmt.Errorf("read the indexes of %s.%s: %w", quoteName(t[0]), quoteName(t[1]), err)
		}
		for _, r := range rows {
			k := Key{t[0], t[1], r["index_name"]}
			idx := defs[k]
			if idx == nil {
				idx = &Index{Key: k, Unique: r["non_unique"] == "0", Type: strings.ToUpper(r["index_type"]), Visible: true}
				// MySQL 8.0: IS_VISIBLE = NO. MariaDB 10.6: IGNORED = YES.
				if strings.EqualFold(r["is_visible"], "NO") || strings.EqualFold(r["ignored"], "YES") {
					idx.Visible = false
				}
				defs[k] = idx
			}
			seq, _ := strconv.Atoi(r["seq_in_index"])
			parts[k] = append(parts[k], part{seq, keyPart(r)})
		}
	}
	out := make([]Index, 0, len(keys))
	for _, k := range keys {
		idx := defs[k]
		if idx == nil {
			out = append(out, Index{Key: k, Missing: true})
			continue
		}
		ps := parts[k]
		sort.Slice(ps, func(i, j int) bool { return ps[i].seq < ps[j].seq })
		for _, p := range ps {
			idx.Columns = append(idx.Columns, p.sql)
		}
		out = append(out, *idx)
	}
	return out, nil
}

func keyPart(r map[string]string) string {
	var s string
	if col := r["column_name"]; col != "" {
		s = quoteName(col)
		if sub := r["sub_part"]; sub != "" {
			s += "(" + sub + ")"
		}
	} else {
		s = "(" + r["expression"] + ")" // MySQL 8.0 functional key part
	}
	if r["collation"] == "D" {
		s += " DESC"
	}
	return s
}

func quoteName(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" }

// Actions for the generated statements.
const (
	ActionInvisible = "invisible"
	ActionDrop      = "drop"
	ActionBoth      = "both"
)

// Statements are the generated DDL for one index: Apply runs on the primary, Undo reverses it.
type Statements struct {
	Index
	Apply, Undo []string
	Note        string
}

// DDL builds the statements for each index. flavor is "mysql" or "mariadb"; version is the primary's @@version.
// MySQL before 8.0 has no invisible indexes, MariaDB before 10.6 no ignored indexes: there, the invisible action is
// an error and the caller should ask for --action drop.
func DDL(indexes []Index, action, flavor, version string) ([]Statements, error) {
	hide, show := "INVISIBLE", "VISIBLE"
	if flavor == "mariadb" {
		hide, show = "IGNORED", "NOT IGNORED"
	}
	if action != ActionDrop && !supportsInvisible(flavor, version) {
		if flavor == "mariadb" {
			return nil, fmt.Errorf("MariaDB %s has no ignored indexes (10.6 and later have them); use --action drop", version)
		}
		return nil, fmt.Errorf("MySQL %s has no invisible indexes (8.0 and later have them); use --action drop", version)
	}
	var out []Statements
	for _, idx := range indexes {
		st := Statements{Index: idx}
		table := quoteName(idx.Schema) + "." + quoteName(idx.Table)
		name := quoteName(idx.Key.Index)
		if idx.Missing {
			st.Note = "no longer exists on the primary"
			out = append(out, st)
			continue
		}
		if action == ActionInvisible || action == ActionBoth {
			if idx.Visible {
				st.Apply = append(st.Apply, fmt.Sprintf("ALTER TABLE %s ALTER INDEX %s %s;", table, name, hide))
				st.Undo = append(st.Undo, fmt.Sprintf("ALTER TABLE %s ALTER INDEX %s %s;", table, name, show))
			} else {
				st.Note = "already " + strings.ToLower(hide)
			}
		}
		if action == ActionDrop || action == ActionBoth {
			st.Apply = append(st.Apply, fmt.Sprintf("ALTER TABLE %s DROP INDEX %s;", table, name))
			undo := fmt.Sprintf("ALTER TABLE %s ADD %s %s (%s);", table, indexKind(idx), name, strings.Join(idx.Columns, ", "))
			if !idx.Visible || action == ActionBoth {
				// Re-create it the way it was before the drop: invisible.
				undo = strings.TrimSuffix(undo, ";") + " " + hide + ";"
			}
			st.Undo = append([]string{undo}, st.Undo...)
		}
		out = append(out, st)
	}
	return out, nil
}

func indexKind(idx Index) string {
	switch {
	case idx.Type == "FULLTEXT":
		return "FULLTEXT INDEX"
	case idx.Type == "SPATIAL":
		return "SPATIAL INDEX"
	case idx.Unique:
		return "UNIQUE INDEX"
	}
	return "INDEX"
}

// supportsInvisible tells whether the server has invisible (MySQL 8.0+) or ignored (MariaDB 10.6+) indexes.
func supportsInvisible(flavor, version string) bool {
	major, minor := versionNumbers(version)
	if major == 0 {
		return true // unknown: assume a current server
	}
	if flavor == "mariadb" {
		return major > 10 || (major == 10 && minor >= 6)
	}
	return major >= 8
}

func versionNumbers(v string) (int, int) {
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return 0, 0
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(strings.TrimLeftFunc(parts[1], func(r rune) bool { return r < '0' || r > '9' }))
	if err1 != nil || err2 != nil {
		return 0, 0
	}
	return major, minor
}
