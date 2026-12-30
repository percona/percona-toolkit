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

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/percona/percona-toolkit/src/go/pt-unused-indexes/unusedindexes"
)

func runArgs(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestArguments(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // no ~/.my.cnf
	cases := []struct {
		args []string
		code int
		want string
	}{
		{[]string{"--help"}, 0, "Usage:"},
		{[]string{"--version"}, 0, "pt-unused-indexes\nVersion 0.1.0\nBuild: unknown using "},
		{nil, 1, "give the PRIMARY server"},
		{[]string{"h=a", "h=b"}, 1, "give one PRIMARY server"},
		{[]string{"--nope", "h=a"}, 1, "unknown flag --nope"},
		{[]string{"h=a", "--action"}, 1, "--action: expected string value"},
		{[]string{"h=a", "--action", "hide"}, 1, `--action must be one of "invisible","drop","both" but got "hide"`},
		{[]string{"h=a", "--format", "xml"}, 1, `--format must be one of "text","json" but got "xml"`},
		{[]string{"h=a", "--color", "red"}, 1, `--color must be one of`},
		{[]string{"h=a", "--recursion-method", "magic"}, 1, `invalid --recursion-method "magic"`},
		{[]string{"h=a", "--recursion-method", "dsn=D=percona"}, 1, "needs D= and t="},
		{[]string{"h=a,x=1"}, 1, `unknown DSN key "x"`},
		{[]string{"h=a", "--config", "f"}, 1, "--config must be the first argument"},
		{[]string{"--config", "/nonexistent/f.conf", "h=a"}, 1, "failed to open config"},
		{[]string{"h=a", "--min-uptime=-1"}, 1, "--min-uptime must be 0 or more"},
	}
	for _, c := range cases {
		code, out, errOut := runArgs(c.args...)
		if code != c.code || !strings.Contains(out+errOut, c.want) {
			t.Errorf("%v: exit %d, output %q %q; want exit %d with %q", c.args, code, out, errOut, c.code, c.want)
		}
	}
}

func TestParseSpec(t *testing.T) {
	cases := map[string]unusedindexes.Node{
		"db1=10.0.0.1:3307":     {Alias: "db1", Addr: unusedindexes.Addr{Host: "10.0.0.1", Port: 3307}},
		"10.0.0.2:3306":         {Alias: "10.0.0.2:3306", Addr: unusedindexes.Addr{Host: "10.0.0.2", Port: 3306}},
		"db3":                   {Alias: "db3:3306", Addr: unusedindexes.Addr{Host: "db3", Port: 3306}},
		" r = [::1]:3310 ":      {Alias: "r", Addr: unusedindexes.Addr{Host: "::1", Port: 3310}},
		"aurora=x.rds.com:3306": {Alias: "aurora", Addr: unusedindexes.Addr{Host: "x.rds.com", Port: 3306}},
	}
	for in, want := range cases {
		got, err := parseSpec(in)
		if err != nil || got != want {
			t.Errorf("%q: got %+v %v, want %+v", in, got, err, want)
		}
	}
	for _, in := range []string{"a=h:0", "a=h:x", "=h:1", "a="} {
		if _, err := parseSpec(in); err == nil {
			t.Errorf("%q should fail", in)
		}
	}
}

func TestInventory(t *testing.T) {
	f := filepath.Join(t.TempDir(), "inventory.txt")
	os.WriteFile(f, []byte("# comment\n\ndb-primary=10.0.0.10:3306\n10.0.0.11:3307\nh=10.0.0.12,P=3308,u=other\n"), 0o600)
	nodes, err := loadInventory(f)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range nodes {
		got = append(got, n.Alias+"|"+n.Addr.String()+"|"+n.DSN)
	}
	want := []string{"db-primary|10.0.0.10:3306|", "10.0.0.11:3307|10.0.0.11:3307|", "10.0.0.12:3308|10.0.0.12:3308|h=10.0.0.12,P=3308,u=other"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
	os.WriteFile(f, []byte("ok=h:1\nbad=h:port\n"), 0o600)
	if _, err := loadInventory(f); err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("err = %v", err)
	}
}

func parse(t *testing.T, args ...string) (*options, []string) {
	t.Helper()
	var out, errb bytes.Buffer
	o, pos, code, done := parseOptions(args, &out, &errb)
	if done {
		t.Fatalf("%v: exit %d: %s%s", args, code, out.String(), errb.String())
	}
	return o, pos
}

func TestConfigFiles(t *testing.T) {
	// The default files are found from the user's home directory (lib/config), so the test gives them with --config,
	// in the same order.
	dir := t.TempDir()
	all, own := filepath.Join(dir, "percona-toolkit.conf"), filepath.Join(dir, "pt-unused-indexes.conf")
	os.WriteFile(all, []byte("# all tools\nuser=percona\naction=both\n"), 0o600)
	os.WriteFile(own, []byte("action = drop\nforce\nno-version-check\n--\nh=primary\n"), 0o600)
	o, pos := parse(t, "--config", all+","+own, "--format", "json")
	if o.User != "percona" || o.Action != "drop" || !o.Force || o.VersionCheck || o.Format != "json" ||
		!reflect.DeepEqual(pos, []string{"h=primary"}) {
		t.Fatalf("options = %+v, positional %v", o, pos)
	}
	// the command line wins over the files
	if o, _ := parse(t, "--config", all+","+own, "--action", "invisible"); o.Action != "invisible" {
		t.Fatalf("action = %q", o.Action)
	}
	// --config '' reads no file
	if o, _ := parse(t, "--config", "", "h=x"); o.User != "" || o.Action != "invisible" {
		t.Fatalf("--config '': options = %+v", o)
	}
}

func TestDefaults(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	o, _ := parse(t, "h=x")
	if o.Action != "invisible" || o.Format != "text" || o.Color != "auto" || o.RecursionMethod != "processlist,hosts" ||
		o.MinUptime != 7 || o.ConnectTimeout != 5 || o.SSLMode != "preferred" || !o.VersionCheck || o.Password != nil {
		t.Fatalf("defaults = %+v", o)
	}
}

func TestShortOptions(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	o, pos := parse(t, "h=p", "-u", "me", "-p", "secret", "-P", "3307", "-h", "host", "-S", "/s", "-F", "/f", "-A", "utf8mb4",
		"-d", "a,b", "-t", "c", "--quiet-summary", "--no-version-check")
	if !reflect.DeepEqual(pos, []string{"h=p"}) || o.User != "me" || o.Password == nil || *o.Password != "secret" || o.Port != "3307" ||
		o.Host != "host" || o.Socket != "/s" || o.DefaultsFile != "/f" || o.Charset != "utf8mb4" || o.Databases != "a,b" ||
		o.Tables != "c" || !o.NoSummary || o.VersionCheck {
		t.Fatalf("options = %+v", o)
	}
	d, err := o.defaults()
	if err != nil || d.Password != "secret" || !d.passwordSet || d.Host != "host" {
		t.Fatalf("defaults = %+v, %v", d, err)
	}
	// an empty password is a password
	if o, _ := parse(t, "h=p", "--password", ""); o.Password == nil || *o.Password != "" {
		t.Fatalf("empty password = %v", o.Password)
	}
}

// TestLive runs against a real server: PT_UNUSED_INDEXES_TEST_DSN=h=127.0.0.1,u=root go test ./...
func TestLive(t *testing.T) {
	d := os.Getenv("PT_UNUSED_INDEXES_TEST_DSN")
	if d == "" {
		t.Skip("set PT_UNUSED_INDEXES_TEST_DSN to run")
	}
	t.Setenv("HOME", t.TempDir())
	code, out, errOut := runArgs(d, "--no-version-check", "--color", "never", "--min-uptime", "0", "--recursion-method", "none")
	if code != 0 || !strings.Contains(out, "Step 2") {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	code, out, _ = runArgs(d, "--no-version-check", "--format", "json", "--recursion-method", "none", "--action", "both")
	if code != 0 || !strings.Contains(out, `"servers_checked": 1`) {
		t.Fatalf("json: exit %d\n%s", code, out)
	}
}
