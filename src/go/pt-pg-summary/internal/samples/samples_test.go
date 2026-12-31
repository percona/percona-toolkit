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
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMaskSecrets(t *testing.T) {
	maskArgs := func(s string) string { return strings.Join(MaskArgs(strings.Split(s, "|")), "|") }
	for _, test := range []struct {
		name     string
		mask     func(string) string
		in, want string
	}{
		{"escaped space", MaskSecrets, `password=alpha\ beta host=db1`, `password=xxx host=db1`},
		{"escaped backslash", MaskSecrets, `password=alpha\\ host=db1`, `password=xxx host=db1`},
		{"backslash at the end", MaskSecrets, `password=alpha\`, `password=xxx`},
		{"closing quote kept", MaskSecrets, `'host=db1 password=alpha\ beta'`, `'host=db1 password=xxx'`},
		{"quoted", MaskSecrets, `password = 'it\'s a secret' host=db1`, `password = xxx host=db1`},
		{"double quotes", MaskSecrets, `password="my secret"s host=db1`, `password=xxx host=db1`},
		{"two secrets", MaskSecrets, `password='' sslpassword=secret host=db1`, `password=xxx sslpassword=xxx host=db1`},
		{"URI with a quote in a command", MaskSecrets, `clean 'postgres://repl:it'\''s secret@db1/app' %r`, `clean 'postgres://repl:xxx@db1/app' %r`},
		{"URI in a command without quotes", MaskSecrets, `wal-push --db postgres://repl:secret@db1/app %p`, `wal-push --db postgres://repl:xxx@db1/app %p`},
		{"URI password with a space", MaskSecrets, `postgresql://repl:my secret@db1/postgres`, `postgresql://repl:xxx@db1/postgres`},
		{"URI parameters", MaskSecrets, `postgresql://db1/postgres?password=it's secret&sslpassword=secret&sslmode=require`, `postgresql://db1/postgres?password=xxx&sslpassword=xxx&sslmode=require`},
		{"URI without a password", MaskSecrets, `copy --from postgres://db1:5432 --to 'postgres://db2:5432' --notify ops@example.com`, `copy --from postgres://db1:5432 --to 'postgres://db2:5432' --notify ops@example.com`},
		{"URI in a command", MaskSecrets, `copy --from "postgres://repl:my secret@db1/a" --to 'postgres://repl:my secret@db2/b' %p`, `copy --from "postgres://repl:xxx@db1/a" --to 'postgres://repl:xxx@db2/b' %p`},
		{"URI parameters in a command", MaskSecrets, `tool "postgres://db1/app?password=my"big secret" 'postgres://db2/app?password=my'big secret' %p`, `tool "postgres://db1/app?password=xxx" 'postgres://db2/app?password=xxx' %p`},
		{"URI parameters without quotes", MaskSecrets, `sh -c 'tool postgres://db1/app?sslpassword=it"s&password=secret'`, `sh -c 'tool postgres://db1/app?sslpassword=xxx&password=xxx'`},
		{"environment", MaskSecrets, `PGPASSWORD=secret pg_receivewal -D /wal`, `PGPASSWORD=xxx pg_receivewal -D /wal`},
		{"no secret", MaskSecrets, `user=repl passfile=/home/repl/.pgpass`, `user=repl passfile=/home/repl/.pgpass`},

		{"quoted in a setting", MaskConfigLine, `primary_conninfo = 'user=repl password=''my secret'' host=db1'  # upstream`, `primary_conninfo = 'user=repl password=xxx'`},
		{"URI in a setting", MaskConfigLine, `primary_conninfo = 'postgres://o''neil:it''s secret@db1/postgres'`, `primary_conninfo = 'postgres://o''neil:xxx@db1/postgres'`},
		{"URI without a password in a setting", MaskConfigLine, `primary_conninfo = 'postgres://db1:5432'  # ask ops@example.com`, `primary_conninfo = 'postgres://db1:5432'  # ask ops@example.com`},
		{"passphrase command", MaskConfigLine, `ssl_passphrase_command 'echo secret'`, `ssl_passphrase_command 'xxx'`},
		{"commented out", MaskConfigLine, `#my.Password=secret`, `#my.Password=xxx`},
		{"name of a public setting", MaskConfigLine, `password_encryption = md5  # or scram-sha-256`, `password_encryption = md5  # or scram-sha-256`},

		{"-c option", maskArgs, "postgres|-D|/data|-c|ssl_passphrase_command=echo secret|-p|5432", "postgres|-D|/data|-c|ssl_passphrase_command=xxx|-p|5432"},
		{"-c without a space", maskArgs, "postgres|-cssl_passphrase_command=echo secret", "postgres|-cssl_passphrase_command=xxx"},
		{"long option", maskArgs, "postgres|--ssl-passphrase-command=echo secret|-c", "postgres|--ssl-passphrase-command=xxx|-c"},
		{"URI in an argument", maskArgs, "pg_receivewal|-d|postgres://db1/app?password=my secret|-D|/wal", "pg_receivewal|-d|postgres://db1/app?password=xxx|-D|/wal"},
		{"URI in an option", maskArgs, "postgres|-c|primary_conninfo=postgres://repl:my secret@db1/app", "postgres|-c|primary_conninfo=postgres://repl:xxx@db1/app"},
		{"URI in a long option", maskArgs, "pg_receivewal|--dbname=postgres://repl:my secret@db1/app", "pg_receivewal|--dbname=postgres://repl:xxx@db1/app"},
		{"value in the next argument", maskArgs, "repmgrd|--password|secret|--verbose", "repmgrd|--password|xxx|--verbose"},
	} {
		if got := test.mask(test.in); got != test.want {
			t.Errorf("%s: %q becomes %q, want %q", test.name, test.in, got, test.want)
		}
	}
}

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
