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
	"strings"
	"unicode/utf8"
)

func Section(title string) string {
	return "# " + title + " " + strings.Repeat("#", max(59-utf8.RuneCountInString(title), 1)) + "\n"
}

func NameVal(name, value string) string {
	return fmt.Sprintf("%25s | %s\n", name, value)
}

type Table struct {
	Header []string
	Rows   [][]string
	Right  []bool
}

func (t Table) String() string {
	widths := make([]int, len(t.Header))
	for i, h := range t.Header {
		widths[i] = utf8.RuneCountInString(h)
	}
	for _, row := range t.Rows {
		for i := 0; i < len(row) && i < len(widths); i++ {
			widths[i] = max(widths[i], utf8.RuneCountInString(row[i]))
		}
	}

	var b strings.Builder
	line := func(cells []string) {
		parts := make([]string, len(widths))
		for i, w := range widths {
			c := ""
			if i < len(cells) {
				c = cells[i]
			}
			pad := strings.Repeat(" ", w-utf8.RuneCountInString(c))
			if i < len(t.Right) && t.Right[i] {
				parts[i] = pad + c
			} else {
				parts[i] = c + pad
			}
		}
		b.WriteString(strings.TrimRight(" "+strings.Join(parts, "  "), " ") + "\n")
	}

	line(t.Header)
	underline := make([]string, len(widths))
	for i, w := range widths {
		underline[i] = strings.Repeat("=", w)
	}
	line(underline)
	for _, row := range t.Rows {
		line(row)
	}
	return b.String()
}

func Dash(v *string) string {
	if v == nil {
		return "-"
	}
	return *v
}
