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

package collect

import (
	"database/sql"

	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/samples"
)

var Global = []Source{
	{
		Name: "server",
		Query: `SELECT version()::text AS version,
       current_setting('server_version_num')::text AS server_version_num,
       pg_postmaster_start_time()::text AS postmaster_start_time,
       now()::text AS now,
       pg_is_in_recovery()::text AS is_in_recovery,
       host(inet_server_addr())::text AS server_addr,
       inet_server_port()::text AS server_port`,
	},
	{
		Name: "settings",
		Query: `SELECT name::text AS name,
       setting::text AS setting,
       unit::text AS unit,
       source::text AS source,
       sourcefile::text AS sourcefile,
       current_setting(name)::text AS value
  FROM pg_settings
 ORDER BY name`,
	},
}

var PerDatabase []Source

func QueryRows(db *sql.DB, query string) *samples.Rows {
	rows, err := db.Query(query)
	if err != nil {
		return &samples.Rows{Error: err.Error()}
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return &samples.Rows{Error: err.Error()}
	}
	out := &samples.Rows{Columns: cols}
	vals := make([]sql.NullString, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return &samples.Rows{Error: err.Error()}
		}
		row := make([]*string, len(cols))
		for i, v := range vals {
			if v.Valid {
				s := samples.MaskSecrets(v.String)
				row[i] = &s
			}
		}
		out.Rows = append(out.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return &samples.Rows{Error: err.Error()}
	}
	return out
}
