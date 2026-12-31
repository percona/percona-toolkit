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
	"time"
)

func title(c *Context) string {
	return Section("Percona Toolkit PostgreSQL Summary Report") + NameVal("System time", systemTime(c))
}

func systemTime(c *Context) string {
	t, err := time.Parse(time.RFC3339, c.Internal("system_time"))
	if err != nil {
		return "(not collected)"
	}
	return fmt.Sprintf("%s (local TZ: %s)", t.UTC().Format("2006-01-02 15:04:05 UTC"), c.Internal("local_tz"))
}

func theEnd(c *Context) string {
	return Section("The End")
}
