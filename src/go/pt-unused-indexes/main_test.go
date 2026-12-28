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
	t.Setenv("HOME", t.TempDir()) // no configuration files
	cases := []struct {
		args []string
		code int
		want string
	}{
		{[]string{"--help"}, 0, "Usage:"},
		{[]string{"--version"}, 0, "pt-unused-indexes\nVersion 0.1.0\nBuild: unknown using "},
		{nil, 1, "give the PRIMARY server"},
		{[]string{"h=a", "h=b"}, 1, "give one PRIMARY server"},
		{[]string{"--nope", "h=a"}, 1, "unknown option --nope"},
		{[]string{"h=a", "--action"}, 1, "option --action needs a value"},
		{[]string{"h=a", "--action", "hide"}, 1, `invalid --action "hide"`},
		{[]string{"h=a", "--format", "xml"}, 1, `invalid --format "xml"`},
		{[]string{"h=a", "--recursion-method", "magic"}, 1, `invalid --recursion-method "magic"`},
		{[]string{"h=a", "--recursion-method", "dsn=D=percona"}, 1, "needs D= and t="},
		{[]string{"h=a,x=1"}, 1, `unknown DSN key "x"`},
		{[]string{"h=a", "--config", "f"}, 1, "--config must be the first option"},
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

func TestConfigFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	os.WriteFile(filepath.Join(home, ".percona-toolkit.conf"), []byte("# all tools\nuser=percona\n"), 0o600)
	os.WriteFile(filepath.Join(home, ".pt-unused-indexes.conf"), []byte("action = drop\nforce\n--\nh=primary\n"), 0o600)
	got, err := configArgs([]string{"--format", "json"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--user=percona", "--action=drop", "--force", "--format", "json", "h=primary"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	own := filepath.Join(home, "own.conf")
	os.WriteFile(own, []byte("min-uptime=1\n"), 0o600)
	if got, _ := configArgs([]string{"--config", own, "h=x"}); !reflect.DeepEqual(got, []string{"--min-uptime=1", "h=x"}) {
		t.Fatalf("--config: got %v", got)
	}
	if _, err := configArgs([]string{"--config", filepath.Join(home, "missing.conf")}); err == nil {
		t.Fatal("a missing --config file is an error")
	}
	os.WriteFile(own, []byte("=x\n"), 0o600)
	if _, err := configArgs([]string{"--config=" + own}); err == nil || !strings.Contains(err.Error(), "line 1") {
		t.Fatalf("err = %v", err)
	}
}

func TestShortOptions(t *testing.T) {
	var o options
	fs := newFlagSet(&o)
	pos, err := parseArgs(fs, []string{"h=p", "-u", "me", "-p", "secret", "-P", "3307", "-h", "host", "-S", "/s", "-F", "/f", "-d", "a,b", "-t", "c", "--quiet-summary"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(pos, []string{"h=p"}) || o.user != "me" || o.password != "secret" || !o.passwordSet || o.port != "3307" ||
		o.host != "host" || o.socket != "/s" || o.defaultsFile != "/f" || o.databases != "a,b" || o.tables != "c" || !o.noSummary {
		t.Fatalf("options = %+v", o)
	}
}

// TestLive runs against a real server: PT_UNUSED_INDEXES_TEST_DSN=h=127.0.0.1,u=root go test ./...
func TestLive(t *testing.T) {
	d := os.Getenv("PT_UNUSED_INDEXES_TEST_DSN")
	if d == "" {
		t.Skip("set PT_UNUSED_INDEXES_TEST_DSN to run")
	}
	t.Setenv("HOME", t.TempDir())
	code, out, errOut := runArgs(d, "--color", "never", "--min-uptime", "0", "--recursion-method", "none")
	if code != 0 || !strings.Contains(out, "Step 2") {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	code, out, _ = runArgs(d, "--format", "json", "--recursion-method", "none", "--action", "both")
	if code != 0 || !strings.Contains(out, `"servers_checked": 1`) {
		t.Fatalf("json: exit %d\n%s", code, out)
	}
}
