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

package samples

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSampleFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "samples")
	dir, err := Create(path)
	require.NoError(t, err)
	empty, special := "", "tab\t new\nline <&> \"q\" \\ ü"
	want := map[string]*Rows{}
	for _, name := range []string{"../../../x", "100%2F", "a/b", "at@at", "it's \\ new\nline"} {
		want[name] = &Rows{Columns: []string{"a", name}, Rows: [][]*string{{nil, &empty}, {&special, &name}}}
		require.NoError(t, dir.WriteRows(FileName("extensions", name), want[name]))
	}
	got, err := dir.PerDB("extensions")
	require.NoError(t, err)
	require.Equal(t, want, got)

	files, err := filepath.Glob(path + "/*")
	require.NoError(t, err)
	require.Len(t, files, len(want))
	for _, file := range append(files, path) {
		if fi, err := os.Stat(file); err != nil || fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s: %v, %v, want no access for others", file, fi.Mode(), err)
		}
	}

	_, err = Open(path)
	require.ErrorContains(t, err, "is not a samples directory")
	require.NoError(t, dir.WriteRows("server", &Rows{}))
	_, err = Open(path)
	require.NoError(t, err, "samples of an interrupted run")
}
