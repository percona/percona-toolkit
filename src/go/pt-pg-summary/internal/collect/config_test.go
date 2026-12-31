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

//go:build linux

package collect

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/samples"
)

func closedDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", "")
	require.NoError(t, err)
	db.Close()
	return db
}

func newDir(t *testing.T) (*samples.Dir, string) {
	t.Helper()
	path := t.TempDir()
	dir, err := samples.Create(path)
	require.NoError(t, err)
	return dir, path
}

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
}

func collectedFiles(t *testing.T, db *sql.DB, root, dataDir string, pid int) []string {
	t.Helper()
	name, file, dirName := "config_file", root+"/postgresql.conf", "data_directory"
	settings := &samples.Rows{Columns: []string{"name", "value"}, Rows: [][]*string{{&name, &file}, {&dirName, &dataDir}}}
	dir, _ := newDir(t)
	collectConfig(db, dir, settings, pid != 0, postmasterInfo{pid: pid})
	b, err := dir.ReadRaw("config-files")
	require.NoError(t, err)
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		if path, reason, ok := samples.ParseConfigHeader(line); ok {
			out = append(out, strings.TrimSpace(strings.TrimPrefix(path, root+"/")+" "+reason))
		} else if strings.HasPrefix(line, "error: ") {
			out = append(out, line)
		}
	}
	return out
}

func checkConfigFiles(t *testing.T, db *sql.DB, pid int) {
	nested, nestedWant := map[string]string{"postgresql.conf": "include '1.conf'"}, []string{"postgresql.conf"}
	for i := 1; i <= configMaxDepth; i++ {
		nested[fmt.Sprintf("%d.conf", i)] = fmt.Sprintf("include '%d.conf'", i+1)
		nestedWant = append(nestedWant, fmt.Sprintf("%d.conf", i))
	}
	for _, test := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"forms of include", map[string]string{
			"postgresql.conf": "INCLUDE = 'sub/it''s.conf' # 'x'\ninclude sub/b.conf\n#include 'c.conf'\ninclude ''\nincluded = 'c.conf'\n",
			"sub/it's.conf":   "include 'a.conf'\n", "sub/a.conf": "", "sub/b.conf": "",
		}, []string{"postgresql.conf", "sub/it's.conf", "sub/a.conf", "sub/b.conf"}},
		{"include_dir", map[string]string{
			"postgresql.conf": "include_dir 'conf.d'\n", "conf.d/b.conf": "", "conf.d/10.conf": "", "conf.d/9.conf": "", "conf.d/B.conf": "",
			"conf.d/.x.conf": "", "conf.d/x.conf.bak": "", "conf.d/dir.conf/x.conf": "",
		}, []string{"postgresql.conf", "conf.d/10.conf", "conf.d/9.conf", "conf.d/B.conf", "conf.d/b.conf"}},
		{"missing files", map[string]string{"postgresql.conf": "include_if_exists 'a.conf'\ninclude 'b.conf'\n"},
			[]string{"postgresql.conf", "b.conf no such file or directory"}},
		{"cycle", map[string]string{"postgresql.conf": "include 'a.conf'\n", "a.conf": "include 'postgresql.conf'\n"},
			[]string{"postgresql.conf", "a.conf"}},
		{"nesting", nested, append(nestedWant, "11.conf maximum nesting depth exceeded")},
		{"directory", map[string]string{"postgresql.conf": "include 'dir'\n", "dir/a.conf": ""}, []string{"postgresql.conf", "dir not a regular file"}},
		{"large file", map[string]string{"postgresql.conf": "include 'a.conf'\n", "a.conf": strings.Repeat("#", configMaxBytes+1)},
			[]string{"postgresql.conf", "a.conf file larger than 1 MiB"}},
		{"ALTER SYSTEM", map[string]string{"postgresql.conf": "", "data/postgresql.auto.conf": ""}, []string{"postgresql.conf", "data/postgresql.auto.conf"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			writeFiles(t, root, test.files)
			if got := collectedFiles(t, db, root, root+"/data", pid); !slices.Equal(got, test.want) {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}

func TestConfigFiles(t *testing.T) {
	db := closedDB(t)
	checkConfigFiles(t, db, os.Getpid())

	const failed = "pq: canceling statement due to lock timeout (55P03)"
	dir, _ := newDir(t)
	collectConfig(db, dir, &samples.Rows{Error: failed}, false, postmasterInfo{})
	if b, err := dir.ReadRaw("config-files"); string(b) != "error: "+failed+"\n" {
		t.Errorf("settings not collected: %q, %v", b, err)
	}
}

func TestConfigFileInContainer(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"etc/a.conf": "ok", "data/x": ""})
	for link, target := range map[string]string{
		"data/link.conf": "../etc/a.conf", "data/dir": "../etc", "data/above.conf": strings.Repeat("../", 30) + "etc/a.conf",
		"data/absolute.conf": "/etc/a.conf", "data/loop.conf": "loop.conf",
	} {
		require.NoError(t, os.Symlink(target, filepath.Join(root, link)))
	}
	require.NoError(t, syscall.Mkfifo(filepath.Join(root, "data/pipe.conf"), 0o600))
	cr := &configReader{root: root, contained: true}
	for path, want := range map[string]error{
		"/etc/a.conf": nil, "/data/link.conf": nil, "/data/dir/a.conf": nil, "/data/above.conf": nil,
		"/data/absolute.conf": errAbsoluteLink, "/data/loop.conf": errTooManyLinks, "/data/pipe.conf": errNotRegular,
	} {
		if b, err := cr.readHostFile(path); err != want || (err == nil) != (string(b) == "ok") {
			t.Errorf("%s: %q, %v, want %v", path, b, err, want)
		}
	}
}
