// This program is copyright 2023-2026 Percona LLC and/or its affiliates.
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
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// toolExecutable is built once in TestMain so the suite is self-contained and
// does not depend on `make build` having run first.
var toolExecutable string

// expectedDir holds the golden output files, one per test case name.
const expectedDir = "tests/expected"

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

// runTests returns before the process exits, so the temporary folder is removed.
func runTests(m *testing.M) int {
	tmp, err := os.MkdirTemp("", "pt-mongodb-log-explainer-test")
	if err != nil {
		panic("cannot create temp dir: " + err.Error())
	}
	defer os.RemoveAll(tmp)

	bin := filepath.Join(tmp, toolname)
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		panic("cannot build " + toolname + " for tests: " + err.Error())
	}
	toolExecutable = bin

	return m.Run()
}

// runTool executes the built binary with the given arguments, expanding the
// optional path glob, and returns stdout only (stderr carries log lines that
// must not pollute the golden output).
func runTool(t *testing.T, args []string, pathGlob string) []byte {
	t.Helper()

	full := append([]string{"--no-version-check"}, args...)
	if pathGlob != "" {
		matches, err := filepath.Glob(pathGlob)
		if err != nil {
			t.Fatalf("bad glob %q: %v", pathGlob, err)
		}
		if len(matches) == 0 {
			t.Fatalf("glob %q matched no files", pathGlob)
		}
		full = append(full, matches...)
	}

	cmd := exec.Command(toolExecutable, full...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("running %s %s failed: %v\nstderr: %s",
			toolExecutable, strings.Join(full, " "), err, stderr.String())
	}
	return stdout.Bytes()
}

// TestCommands runs each command against the fixture logs and compares stdout to
// a golden file. Set UPDATE_GOLDEN=1 to (re)generate the golden files.
//
// Each case is executed several times because map iteration and file read order
// are randomized in Go; this guards against accidental non-determinism.
func TestCommands(t *testing.T) {
	cases := []struct {
		name string
		args []string
		path string
	}{
		{"summary_replicaset", []string{"summary", "--no-color"}, "tests/logs/replicaset/*.log"},
		{"summary_sharded", []string{"summary", "--no-color"}, "tests/logs/sharded/*.log"},
		{"whois_ip", []string{"whois", "--no-color", "192.168.1.10"}, "tests/logs/replicaset/*.log"},
		{"whois_nodename", []string{"whois", "--no-color", "mongo-rs0-0"}, "tests/logs/replicaset/*.log"},
		{"whois_id", []string{"whois", "--no-color", "0"}, "tests/logs/replicaset/*.log"},
		{"timeline_all", []string{"timeline", "--no-color"}, "tests/logs/replicaset/*.log"},
		{"timeline_replication", []string{"timeline", "--replication", "--no-color"}, "tests/logs/replicaset/*.log"},
		{"timeline_elections", []string{"timeline", "--elections", "--no-color"}, "tests/logs/replicaset/*.log"},
		{"timeline_json", []string{"timeline", "--json"}, "tests/logs/replicaset/*.log"},
		{"timeline_sharding", []string{"timeline", "--sharding", "--no-color"}, "tests/logs/sharded/*.log"},
		{"list_all", []string{"list", "--all", "--no-color"}, "tests/logs/replicaset/*.log"},
		{"regex_list", []string{"regex-list"}, ""},

		// Real-world MongoDB 7.0 structured (JSON) log shape. Guards the version
		// parser against false positives (OS release, driver version, loopback IP).
		{"summary_standalone_70", []string{"summary", "--no-color"}, "tests/logs/standalone/*.log"},
		{"list_standalone_70", []string{"list", "--all", "--no-color"}, "tests/logs/standalone/*.log"},

		// Real logs from every supported release, trimmed and with host names and IPs replaced.
		// The replica sets go through a stepdown, a restart, a crash and a reconfig. The sharded
		// clusters have one successful and one failed chunk migration.
		{"summary_json_replicaset_44", []string{"summary", "--no-color"}, "tests/logs/json-replicaset/4.4/*.log"},
		{"list_json_replicaset_44", []string{"list", "--all", "--no-color"}, "tests/logs/json-replicaset/4.4/*.log"},
		{"timeline_json_replicaset_44", []string{"timeline", "--no-color"}, "tests/logs/json-replicaset/4.4/*.log"},
		{"summary_json_replicaset_50", []string{"summary", "--no-color"}, "tests/logs/json-replicaset/5.0/*.log"},
		{"list_json_replicaset_50", []string{"list", "--all", "--no-color"}, "tests/logs/json-replicaset/5.0/*.log"},
		{"timeline_json_replicaset_50", []string{"timeline", "--no-color"}, "tests/logs/json-replicaset/5.0/*.log"},
		{"summary_json_replicaset_60", []string{"summary", "--no-color"}, "tests/logs/json-replicaset/6.0/*.log"},
		{"list_json_replicaset_60", []string{"list", "--all", "--no-color"}, "tests/logs/json-replicaset/6.0/*.log"},
		{"timeline_json_replicaset_60", []string{"timeline", "--no-color"}, "tests/logs/json-replicaset/6.0/*.log"},
		{"summary_json_replicaset_70", []string{"summary", "--no-color"}, "tests/logs/json-replicaset/7.0/*.log"},
		{"list_json_replicaset_70", []string{"list", "--all", "--no-color"}, "tests/logs/json-replicaset/7.0/*.log"},
		{"timeline_json_replicaset_70", []string{"timeline", "--no-color"}, "tests/logs/json-replicaset/7.0/*.log"},
		{"summary_json_replicaset_80", []string{"summary", "--no-color"}, "tests/logs/json-replicaset/8.0/*.log"},
		{"list_json_replicaset_80", []string{"list", "--all", "--no-color"}, "tests/logs/json-replicaset/8.0/*.log"},
		{"timeline_json_replicaset_80", []string{"timeline", "--no-color"}, "tests/logs/json-replicaset/8.0/*.log"},
		{"list_cluster", []string{"list", "--cluster", "--no-color"}, "tests/logs/replicaset/*.log"},
		{"list_skip_merge", []string{"--skip-merge", "list", "--states", "--no-color"}, "tests/logs/replicaset/*.log"},
		{"list_merge_by_directory", []string{"--merge-by-directory", "list", "--states", "--no-color"}, "tests/logs/json-replicaset/*/mongo-0.log"},
		{"list_custom_regex", []string{"--custom-regexes=transition to primary=custom event", "list", "--events", "--no-color"}, "tests/logs/replicaset/*.log"},
		{"timeline_window", []string{"--since=2024-06-01T12:00:03Z", "--until=2024-06-01T12:00:10Z", "timeline", "--no-color"}, "tests/logs/replicaset/*.log"},
		{"timeline_timezone_limit", []string{"timeline", "--timezone=America/New_York", "--limit=3", "--no-color"}, "tests/logs/replicaset/*.log"},
		{"ctx_json_replicaset_80", []string{"ctx"}, "tests/logs/json-replicaset/8.0/*.log"},
		{"timeline_mongos_80", []string{"timeline", "--no-color"}, "tests/logs/json-sharded/8.0/mongos.log"},
		{"summary_json_sharded_44", []string{"summary", "--no-color"}, "tests/logs/json-sharded/4.4/*.log"},
		{"timeline_json_sharded_44", []string{"timeline", "--sharding", "--no-color"}, "tests/logs/json-sharded/4.4/*.log"},
		{"summary_json_sharded_80", []string{"summary", "--no-color"}, "tests/logs/json-sharded/8.0/*.log"},
		{"timeline_json_sharded_80", []string{"timeline", "--sharding", "--no-color"}, "tests/logs/json-sharded/8.0/*.log"},
	}

	update := os.Getenv("UPDATE_GOLDEN") != ""

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			goldenPath := filepath.Join(expectedDir, tc.name)

			var first []byte
			const runs = 5
			for i := 0; i < runs; i++ {
				out := runTool(t, tc.args, tc.path)
				if i == 0 {
					first = out
					continue
				}
				if !bytes.Equal(first, out) {
					t.Fatalf("non-deterministic output across runs for %q:\n--- run 0 ---\n%s\n--- run %d ---\n%s",
						tc.name, first, i, out)
				}
			}

			if update {
				if err := os.MkdirAll(expectedDir, 0o755); err != nil {
					t.Fatalf("cannot create %s: %v", expectedDir, err)
				}
				if err := os.WriteFile(goldenPath, first, 0o644); err != nil {
					t.Fatalf("cannot write golden %s: %v", goldenPath, err)
				}
				return
			}

			want, err := os.ReadFile(goldenPath)
			if err != nil {
				t.Fatalf("cannot read golden %s (run with UPDATE_GOLDEN=1 to create): %v", goldenPath, err)
			}
			if !bytes.Equal(want, first) {
				t.Errorf("output mismatch for %q\n%s", tc.name, firstDiff(want, first))
			}
		})
	}
}

// firstDiff returns a short human-readable description of the first line that
// differs between want and got.
func firstDiff(want, got []byte) string {
	wl := strings.Split(string(want), "\n")
	gl := strings.Split(string(got), "\n")
	n := len(wl)
	if len(gl) < n {
		n = len(gl)
	}
	for i := 0; i < n; i++ {
		if wl[i] != gl[i] {
			return "first difference at line " + itoa(i+1) +
				"\n  want: " + wl[i] +
				"\n  got:  " + gl[i]
		}
	}
	if len(wl) != len(gl) {
		return "outputs have different line counts: want " + itoa(len(wl)) + ", got " + itoa(len(gl))
	}
	return "(no line-level difference found)"
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	var b [20]byte
	p := len(b)
	for i > 0 {
		p--
		b[p] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		p--
		b[p] = '-'
	}
	return string(b[p:])
}

// TestVersionOption verifies that --version prints the tool name and a version
// line. The version value comes from the build (ldflags); when built without
// ldflags it falls back to an empty string, so we only require the labels.
func TestVersionOption(t *testing.T) {
	out, err := exec.Command(toolExecutable, "--version").Output()
	if err != nil {
		t.Fatalf("error executing %s --version: %v", toolname, err)
	}
	re := regexp.MustCompile(`(?s)` + regexp.QuoteMeta(toolname) + `.*Version.*Build:.*Commit:`)
	if !re.Match(out) {
		t.Errorf("%s --version produced unexpected output:\n%s", toolname, out)
	}
}

func writeLog(t *testing.T, name string, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func jsonLog(ts, msg, attr string) string {
	return `{"t":{"$date":"` + ts + `"},"s":"I","c":"REPL","id":1,"ctx":"main","msg":"` + msg + `","attr":` + attr + `}`
}

func startLine(host, port string) string {
	return jsonLog("2024-06-01T12:00:00.000Z", "MongoDB starting", `{"pid":1,"port":`+port+`,"host":"`+host+`"}`)
}

func stateLine(ts, state string) string {
	return jsonLog(ts, "Replica set state transition", `{"newState":"`+state+`","oldState":"RECOVERING"}`)
}

func TestTwoServersOnOneHostStaySeparate(t *testing.T) {
	a := writeLog(t, "a.log", startLine("box", "27017"), stateLine("2024-06-01T12:09:00.000Z", "SECONDARY"))
	b := writeLog(t, "b.log", startLine("box", "27018"), stateLine("2024-06-01T12:03:00.000Z", "ARBITER"))
	out := string(runTool(t, []string{"list", "--all", "--no-color", a, b}, ""))
	for _, want := range []string{"box:27017", "box:27018", "SECONDARY", "ARBITER"} {
		if !strings.Contains(out, want) {
			t.Errorf("%q is missing in:\n%s", want, out)
		}
	}
}

func TestDamagedLogsKeepTheOtherLines(t *testing.T) {
	long := `{"x":"` + strings.Repeat("a", 17*1024*1024) + `"}`
	files := map[string]string{
		"long line": writeLog(t, "long.log", startLine("n1", "27017"), long, stateLine("2024-06-01T12:00:05.000Z", "ARBITER")),
		"NUL block": writeLog(t, "nul.log", strings.Repeat("\x00", 17*1024*1024)+startLine("n1", "27017"), stateLine("2024-06-01T12:00:05.000Z", "ARBITER")),
		"bad UTF-8": writeLog(t, "utf8.log", startLine("n1", "27017"), "2024-06-01T12:00:05.000+0000 I  REPL     [caf\xe9] transition to ARBITER from STARTUP2"),
	}
	for name, path := range files {
		for _, args := range [][]string{{"timeline"}, {"timeline", "--full-scan"}, {"summary"}, {"list", "--all"}} {
			out := string(runTool(t, append(append([]string{"--no-color"}, args...), path), ""))
			if !strings.Contains(out, "ARBITER") || !strings.Contains(out, "n1") {
				t.Errorf("%s: %v lost events:\n%.500s", name, args, out)
			}
		}
	}
}

func TestQueryTextDoesNotChangeTheNode(t *testing.T) {
	path := writeLog(t, "q.log", startLine("real", "27017"), stateLine("2024-06-01T12:00:05.000Z", "SECONDARY"),
		jsonLog("2024-06-01T12:00:06.000Z", "Slow query", `{"ns":"shop.rollbacks","command":{"q":"MongoDB starting transition to primary","host":"evil","newState":"PRIMARY"},"durationMillis":1500000}`))
	out := string(runTool(t, []string{"--no-color", "list", "--all", path}, ""))
	for _, bad := range []string{"evil", "rollback", "PRIMARY"} {
		if strings.Contains(out, bad) {
			t.Errorf("%q came from the query text:\n%s", bad, out)
		}
	}
	if out := string(runTool(t, []string{"--no-color", "timeline", path}, "")); !strings.Contains(out, "durationMillis=1500000") {
		t.Errorf("duration is not printed in full:\n%s", out)
	}
}

func TestSinceUsesTheTimeNotTheLocalDate(t *testing.T) {
	path := writeLog(t, "tz.log", "2024-06-01T12:00:00.000-0500 I  CONTROL  [main] MongoDB starting : pid=1 port=27017 64-bit host=n1",
		"2024-06-01T23:30:00.000-0500 I  REPL     [main] transition to ARBITER from STARTUP2")
	out := string(runTool(t, []string{"--no-color", "--since=2024-06-02T04:00:00Z", "list", "--all", path}, ""))
	if !strings.Contains(out, "ARBITER") {
		t.Errorf("an event inside the window is missing:\n%s", out)
	}
}

func TestStdinAndRepeatedFiles(t *testing.T) {
	path := writeLog(t, "n.log", startLine("n1", "27017"))
	for _, args := range [][]string{{"timeline"}, {"list", "--all"}, {"summary"}} {
		in, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(toolExecutable, append(append([]string{"--no-version-check", "--no-color"}, args...), "/dev/stdin")...)
		cmd.Stdin = in
		out, err := cmd.Output()
		in.Close()
		if err != nil || !strings.Contains(string(out), "n1") {
			t.Errorf("%v from /dev/stdin: %v\n%s", args, err, out)
		}
	}
	out := string(runTool(t, []string{"--no-color", "timeline", path, path}, ""))
	if n := strings.Count(out, "PROCESS_START"); n != 1 {
		t.Errorf("a file given twice produced %d start events", n)
	}
}

func TestControlCharactersNeverReachTheOutput(t *testing.T) {
	path := writeLog(t, "e\x1b[2J\u009b31m\u202e.log", stateLine("2024-06-01T12:00:05.000Z", "SECONDARY"),
		`{"t":{"$date":"2024-06-01T12:00:06.000Z"},"s":"I","c":"REPL","ctx":"m","msg":"Lost election \u009b31m","attr":{"error":{"\u009b31mX":1}}}`,
		`{"t":{"$date":"2024-06-01T12:00:06.500Z"},"s":"I","c":"CONTROL","ctx":"mongosMain","msg":"Build Info","attr":{}}`,
		"{\"t\":{\"$date\":\"2024-06-01T12:00:07.000Z\"},\"s\":\"I\",\"c\":\"NETWORK\",\"ctx\":\"m\",\"msg\":\"client metadata\",\"attr\":{\"doc\":{\"mongos\":{\"host\":\"\x1b[2J\u009bevil\u202e:27017\"}}}}")
	for _, args := range [][]string{{"timeline", path}, {"timeline", "--json", path}, {"list", "--all", path}, {"list", "--all", "-v", path}, {"list", "--all", "--custom-regexes=client=", path}, {"ctx", path}, {"whois", "evil", path}, {"summary", path}, {"timeline", path + ".missing"}} {
		cmd := exec.Command(toolExecutable, append([]string{"--no-version-check", "--no-color"}, args...)...)
		out, _ := cmd.CombinedOutput()
		if strings.ContainsAny(string(out), "\x1b\u009b\u202e") {
			t.Errorf("%v printed a control character: %q", args[0], out)
		}
	}
}

func TestErrorsAreReported(t *testing.T) {
	good := writeLog(t, "good.log", startLine("n1", "27017"))
	for _, args := range [][]string{
		{"list", "--all", good, "/nonexistent.log"}, {"whois", "n1", good, "/nonexistent.log"},
		{"summary", good, "/nonexistent.log"}, {"timeline", good, "/nonexistent.log"}, {"ctx", good, "/nonexistent.log"},
		{"whois", "unknown-node", good}, {"--grep-cmd=/bin/sh", "timeline", good}, {"--exclude-regexes=x", "timeline", good},
	} {
		if err := exec.Command(toolExecutable, append([]string{"--no-version-check"}, args...)...).Run(); err == nil {
			t.Errorf("%v returned success", args)
		}
	}
}

const (
	stepDownCommand  = "Attempting to step down in response to replSetStepDown command"
	stepDownShutdown = "Stepping down the ReplicationCoordinator for shutdown"
	leavePrimary     = `{"newState":"SECONDARY","oldState":"PRIMARY"}`
)

func TestStepDownNeedsTheStateChange(t *testing.T) {
	primary := jsonLog("2024-06-01T12:00:01.000Z", "Replica set state transition", `{"newState":"PRIMARY","oldState":"SECONDARY"}`)
	secondary := stateLine("2024-06-01T12:00:01.000Z", "SECONDARY")
	left := jsonLog("2024-06-01T12:00:05.001Z", "Replica set state transition", leavePrimary)
	command := jsonLog("2024-06-01T12:00:05.000Z", stepDownCommand, "{}")
	shutdown := jsonLog("2024-06-01T12:00:05.000Z", stepDownShutdown, "{}")
	added := jsonLog("2024-06-01T12:00:02.000Z", "Appended the field. Upon transition to SECONDARY, this field will be automatically removed", "{}")
	cases := []struct {
		name  string
		lines []string
		want  int
		state string
	}{
		{"command", []string{primary, command, left}, 1, "SECONDARY"},
		{"failed command", []string{primary, command}, 0, "PRIMARY"},
		{"shutdown of the primary", []string{primary, shutdown, left}, 1, "SECONDARY"},
		{"shutdown of a secondary", []string{secondary, shutdown}, 0, "SECONDARY"},
		{"rotated log of the primary", []string{shutdown, left}, 1, "SECONDARY"},
		{"rotated log of a secondary", []string{shutdown}, 0, ""},
		{"after rs.add", []string{primary, added, shutdown, left}, 1, "SECONDARY"},
		{"live primary after rs.add", []string{primary, added}, 0, "PRIMARY"},
	}
	for _, tc := range cases {
		path := writeLog(t, "n.log", append([]string{startLine("n1", "27017")}, tc.lines...)...)
		if strings.HasPrefix(tc.name, "rotated") {
			path = writeLog(t, "n.log", tc.lines...)
		}
		if n := strings.Count(string(runTool(t, []string{"--no-color", "-v", "timeline", path}, "")), "[STEPDOWN]"); n != tc.want {
			t.Errorf("%s: timeline shows %d step downs, want %d", tc.name, n, tc.want)
		}
		if n := strings.Count(string(runTool(t, []string{"--no-color", "-v", "list", "--all", path}, "")), "step down"); n != tc.want {
			t.Errorf("%s: list shows %d step downs, want %d", tc.name, n, tc.want)
		}
		if tc.state == "" {
			continue
		}
		if out := string(runTool(t, []string{"--no-color", "summary", path}, "")); !strings.Contains(out, "State:       "+tc.state) {
			t.Errorf("%s: summary does not say %s:\n%s", tc.name, tc.state, out)
		}
		if out := string(runTool(t, []string{"ctx", path}, "")); !strings.Contains(out, `"State": "`+tc.state+`"`) {
			t.Errorf("%s: ctx does not say %s", tc.name, tc.state)
		}
	}

	path := writeLog(t, "n.log", startLine("n1", "27017"), primary, shutdown, left)
	out := string(runTool(t, []string{"--no-color", "--since=2024-06-01T12:00:04Z", "list", "--cluster", path}, ""))
	if !strings.Contains(out, "step down") || !strings.Contains(out, "n1") {
		t.Errorf("--since hides the step down or the node name:\n%s", out)
	}
}

func TestPreFilterFindsTheSameEventsAsFullScan(t *testing.T) {
	path := writeLog(t, "n.log",
		"2024-06-01T12:00:00.000+0000 I  REPL     [replexec-0] Member b:27017 is now in state RS_DOWN - interrupted at shutdown",
		"2024-06-01T12:00:01.000+0000 I  REPL     [replexec-0] Member b:27017 is now in state STARTUP2",
		"2024-06-01T12:00:02.000+0000 I  REPL     [replexec-0] transition to RECOVERING from STARTUP2",
		"2024-06-01T12:00:03.000+0000 I  ELECTION [replexec-0] Lost election")
	fast := runTool(t, []string{"--no-color", "timeline", path}, "")
	full := runTool(t, []string{"--no-color", "timeline", "--full-scan", path}, "")
	if !bytes.Equal(fast, full) || bytes.Count(fast, []byte("\n")) != 4 {
		t.Errorf("default scan:\n%s\nfull scan:\n%s", fast, full)
	}
}

func TestWhoisReadsAPipe(t *testing.T) {
	path := writeLog(t, "n.log", startLine("n1", "27017"),
		jsonLog("2024-06-01T12:00:01.000Z", "New replica set config in use", `{"config":{"_id":"rs0","version":1,"members":[{"_id":0,"host":"n1:27017"},{"_id":1,"host":"n2:27017"}]}}`))
	for _, search := range []string{"n1", "rs0/1", "n2:27017"} {
		cat := exec.Command("cat", path)
		pipe, err := cat.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(toolExecutable, "--no-version-check", "--no-color", "whois", search, "/dev/stdin")
		cmd.Stdin = pipe
		if err := cat.Start(); err != nil {
			t.Fatal(err)
		}
		out, err := cmd.CombinedOutput()
		_ = cat.Wait()
		if err != nil || !strings.Contains(string(out), "rs0") {
			t.Errorf("whois %s: %v\n%s", search, err, out)
		}
	}
}

func TestStepDownWithoutTheStateChange(t *testing.T) {
	primary := jsonLog("2024-06-01T12:00:01.000Z", "Replica set state transition", `{"newState":"PRIMARY","oldState":"SECONDARY"}`)
	path := writeLog(t, "n.log", startLine("n1", "27017"), primary, jsonLog("2024-06-01T12:00:05.000Z", "Stepping down from primary in response to heartbeat", "{}"))
	if out := string(runTool(t, []string{"--no-color", "summary", path}, "")); !strings.Contains(out, "SECONDARY") {
		t.Errorf("summary:\n%s", out)
	}
	if out := string(runTool(t, []string{"ctx", path}, "")); !strings.Contains(out, `"State": "SECONDARY"`) {
		t.Errorf("ctx:\n%s", out)
	}
	slow := writeLog(t, "n.log", startLine("n1", "27017"), primary, jsonLog("2024-06-01T12:00:05.000Z", stepDownCommand, "{}"),
		jsonLog("2024-06-01T12:10:05.000Z", "Replica set state transition", leavePrimary))
	if out := string(runTool(t, []string{"--no-color", "timeline", slow}, "")); !strings.Contains(out, "[STEPDOWN]") {
		t.Errorf("a slow step down is missing:\n%s", out)
	}
}

func TestLegacyNamesAreNotEvents(t *testing.T) {
	path := writeLog(t, "n.log",
		"2024-06-01T12:00:00.000+0000 I  REPL     [r] transition to RECOVERING from STARTUP2",
		"2024-06-01T12:00:01.000+0000 I  REPL_HB  [r] Heartbeat to election-down-2:27017 failed after 2 retries",
		"2024-06-01T12:00:02.000+0000 I  SHARDING [r] Refresh for collection shop.rollback took 1 ms",
		"2024-06-01T12:00:03.000+0000 I  NETWORK  [r] query on shop.election")
	out := string(runTool(t, []string{"--no-color", "list", "--all", path}, ""))
	if strings.Contains(out, "election") || strings.Contains(out, "rollback") {
		t.Errorf("a name was shown as an event:\n%s", out)
	}
}

func TestPipedLogLeavesNoFileAndNoTemporaryName(t *testing.T) {
	path := writeLog(t, "n.log", stateLine("2024-06-01T12:00:05.000Z", "SECONDARY"))
	for _, args := range [][]string{{"ctx", "/dev/stdin"}, {"summary", "/dev/stdin"}, {"whois", "nosuch", "/dev/stdin"}} {
		tmp := t.TempDir()
		cat := exec.Command("cat", path)
		pipe, err := cat.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(toolExecutable, append([]string{"--no-version-check", "--no-color"}, args...)...)
		cmd.Stdin = pipe
		cmd.Env = append(os.Environ(), "TMPDIR="+tmp)
		if err := cat.Start(); err != nil {
			t.Fatal(err)
		}
		out, _ := cmd.CombinedOutput()
		_ = cat.Wait()
		if strings.Contains(string(out), tmp) {
			t.Errorf("%v shows the temporary file:\n%s", args, out)
		}
		if left, _ := os.ReadDir(tmp); len(left) != 0 {
			t.Errorf("%v left %d temporary entries", args, len(left))
		}
	}
}

func TestPreFilterCoversEveryTextEvent(t *testing.T) {
	var lines []string
	for i, text := range []string{
		"I  REPL     [r] rolling back to common point",
		"I  NETWORK  [r] DNS lookup failed for b",
		"I  COMMAND  [conn1] command shop.items command: find { find: \"items\" } 12345ms",
		"I  COMMAND  [conn1] command shop.items ok:0 errName:WriteConcernFailed",
		"I  REPL     [r] can't see a majority of the set, relinquishing primary",
		"I  REPL     [r] Stepped down",
		"I  REPL     [r] Changed sync source from empty to b:27017",
	} {
		lines = append(lines, "2024-06-01T12:00:0"+itoa(i)+".000+0000 "+text)
	}
	path := writeLog(t, "n.log", lines...)
	fast := runTool(t, []string{"--no-color", "timeline", path}, "")
	full := runTool(t, []string{"--no-color", "timeline", "--full-scan", path}, "")
	if !bytes.Equal(fast, full) || bytes.Count(full, []byte("\n")) != len(lines) {
		t.Errorf("default scan:\n%s\nfull scan:\n%s", fast, full)
	}
}

func TestSummaryJoinsRotatedLogs(t *testing.T) {
	primary := stateLine("2024-06-01T12:00:05.000Z", "PRIMARY")
	newer := stateLine("2024-06-01T13:00:00.000Z", "SECONDARY")
	summary := func(files map[string][]string) string {
		dir := t.TempDir()
		args := []string{"--no-color", "summary"}
		for name, lines := range files {
			path := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			args = append(args, path)
		}
		return string(runTool(t, args, ""))
	}
	self := jsonLog("2024-06-01T13:00:00.000Z", "Found self in config", `{"hostAndPort":"n1:27017"}`)
	connects := jsonLog("2024-06-01T13:00:00.000Z", "Connecting", `{"hostAndPort":"n1:27017"}`) // a shard also connects to itself
	old := []string{startLine("n1", "27017"), primary}
	for _, rotated := range []string{"mongod.log.1", "mongod.log-20240601", "mongod.log.2024-06-01T13-00-00"} {
		// Either file can be the newer one: mongod renames the old log.
		for _, files := range []map[string][]string{
			{"mongod.log": old, rotated: {self, connects, newer}},
			{rotated: old, "mongod.log": {self, newer}},
		} {
			out := summary(files)
			if strings.Count(out, "State:") != 1 || !strings.Contains(out, "SECONDARY") || !strings.Contains(out, "  n1\n") || !strings.Contains(out, "n1:27017") {
				t.Errorf("%s is not joined:\n%s", rotated, out)
			}
		}
	}

	hostOnly := jsonLog("2024-06-01T12:59:00.000Z", "Process Details", `{"host":"n1"}`)
	hostOnly = strings.Replace(hostOnly, `"c":"REPL"`, `"c":"CONTROL"`, 1)
	if out := summary(map[string][]string{"a.log": old, "b.log": {hostOnly, newer}}); strings.Count(out, "State:") != 1 || !strings.Contains(out, "n1:27017") {
		t.Errorf("same host name is not joined:\n%s", out)
	}
	if out := summary(map[string][]string{"mongod.log": old, "mongod.log.1": {newer}}); strings.Count(out, "State:") != 1 || !strings.Contains(out, "SECONDARY") || !strings.Contains(out, "n1:27017") {
		t.Errorf("rotated log with no host:port is not joined:\n%s", out)
	}

	otherDomain := strings.Replace(hostOnly, `"n1"`, `"n1.west.com"`, 1)
	peer := jsonLog("2024-06-01T13:00:00.000Z", "Member is in new state", `{"hostAndPort":"n1:27017","newState":"PRIMARY"}`)
	later := stateLine("2024-06-01T14:00:00.000Z", "PRIMARY")
	for name, files := range map[string]map[string][]string{
		"names the other as peer":                                  {"mongod.log": old, "mongod.log.1": {peer, later}},
		"heartbeat to the other":                                   {"mongod.log": old, "mongod.log.1": {jsonLog("2024-06-01T13:00:00.000Z", "Heartbeat failed after max retries", `{"target":"n1:27017","error":{"code":6,"errmsg":"x"}}`), later}},
		"syncs from the other":                                     {"mongod.log": old, "mongod.log.1": {jsonLog("2024-06-01T13:00:00.000Z", "Changed sync source", `{"syncSource":"n1:27017"}`), later}},
		"peer with its domain":                                     {"mongod.log": old, "mongod.log.1": {strings.Replace(peer, "n1:27017", "N1.example.com:27017", 1), later}},
		"text peer without its domain":                             {"mongod.log": {startLine("n1.example.com", "27017"), primary}, "mongod.log.1": {peer, later}},
		"text: Changed sync source from empty to n1:27017":         {"mongod.log": old, "mongod.log.1": {"2024-06-01T13:00:00.000+0000 I  REPL     [r] Changed sync source from empty to n1:27017", "2024-06-01T14:00:00.000+0000 I  REPL     [r] transition to SECONDARY from RECOVERING"}},
		"text: Clearing sync source n1:27017 to choose a new one.": {"mongod.log": old, "mongod.log.1": {"2024-06-01T13:00:00.000+0000 I  REPL     [r] Clearing sync source n1:27017 to choose a new one.", "2024-06-01T14:00:00.000+0000 I  REPL     [r] transition to SECONDARY from RECOVERING"}},
		"text: Resetting sync source to empty, which was n1:27017": {"mongod.log": old, "mongod.log.1": {"2024-06-01T13:00:00.000+0000 I  REPL     [r] Resetting sync source to empty, which was n1:27017", "2024-06-01T14:00:00.000+0000 I  REPL     [r] transition to SECONDARY from RECOVERING"}},
		"text: sync source candidate: n1:27017":                    {"mongod.log": old, "mongod.log.1": {"2024-06-01T13:00:00.000+0000 I  REPL     [r] sync source candidate: n1:27017", "2024-06-01T14:00:00.000+0000 I  REPL     [r] transition to SECONDARY from RECOVERING"}},
		"finds itself as another member":                           {"mongod.log": old, "mongod.log.1": {strings.Replace(self, "n1", "n2", 1), later}},
		"connects to the other":                                    {"mongod.log": old, "mongod.log.1": {jsonLog("2024-06-01T13:00:00.000Z", "Connecting", `{"hostAndPort":"n1:27017"}`), later}},
		"text: Connecting to n1:27017":                             {"mongod.log": old, "mongod.log.1": {"2024-06-01T13:00:00.000+0000 I  ASIO     [r] Connecting to n1:27017", "2024-06-01T14:00:00.000+0000 I  REPL     [r] transition to SECONDARY from RECOVERING"}},
		"text peer":                                                {"mongod.log": old, "mongod.log.1": {"2024-06-01T13:00:00.000+0000 I  REPL     [r] Member n1:27017 is now in state PRIMARY", "2024-06-01T14:00:00.000+0000 I  REPL     [r] transition to SECONDARY from RECOVERING"}},
		"written at the same time":                                 {"mongod.log": append(old[:2:2], later), "mongod.log.1": {newer, stateLine("2024-06-01T13:30:00.000Z", "SECONDARY")}},
		"same short host name":                                     {"a.log": {startLine("n1.east.com", "27017"), primary}, "b.log": {otherDomain, newer}},
		"other replica set":                                        {"mongod.log": {configLine("rsa", "x")}, "mongod.log.1": {strings.Replace(configLine("rsb", "x"), "12:00:01", "13:00:01", 1)}},
		"other folder":                                             {"a/mongod.log": old, "b/mongod.log.1": {newer}},
		"numbered nodes":                                           {"mongo-0.log": old, "mongo-1.log": {newer}},
		"two ports on host":                                        {"a.log": old, "b.log": {startLine("n1", "27018"), primary}, "c.log": {hostOnly, newer}},
	} {
		if out := summary(files); strings.Count(out, "State:") != len(files) {
			t.Errorf("%s: different nodes were joined:\n%s", name, out)
		}
	}
}

func configLine(set, host string) string {
	return jsonLog("2024-06-01T12:00:01.000Z", "New replica set config in use", `{"config":{"_id":"`+set+`","version":1,"members":[{"_id":0,"host":"`+host+`:27017"}]}}`)
}

func TestMemberIDsBelongToAReplicaSet(t *testing.T) {
	a := writeLog(t, "a.log", startLine("node-a", "27017"), configLine("rsa", "node-a"))
	b := writeLog(t, "b.log", startLine("node-b", "27017"), configLine("rsb", "node-b"))
	out := string(runTool(t, []string{"ctx", a, b}, ""))
	if strings.Contains(out, `"0":`) || !strings.Contains(out, `"rsa/0"`) || !strings.Contains(out, `"rsb/0"`) {
		t.Errorf("member ids are not stored per replica set:\n%s", out)
	}
	out = string(runTool(t, []string{"--no-color", "whois", "0", a, b}, ""))
	if !strings.Contains(out, "node-a") || !strings.Contains(out, "node-b") {
		t.Errorf("whois 0:\n%s", out)
	}
	for _, search := range []string{"0", "rsa/0"} {
		if err := exec.Command(toolExecutable, "--no-version-check", "whois", "--type", "nodename", search, a, b).Run(); err == nil {
			t.Errorf("whois --type nodename %s returned success", search)
		}
	}
}

func TestRotatedLogsShareOneColumn(t *testing.T) {
	primary := stateLine("2024-06-01T12:00:05.000Z", "PRIMARY")
	details := strings.Replace(jsonLog("2024-06-01T13:00:00.000Z", "Process Details", `{"pid":"1","port":27017,"architecture":"64-bit","host":"n1"}`), `"c":"REPL"`, `"c":"CONTROL"`, 1)
	for name, first := range map[string]string{
		"JSON": details,
		"text": "2024-06-01T13:00:00.000+0000 I  CONTROL  [conn3] pid=1 port=27017 64-bit host=n1",
	} {
		dir := t.TempDir()
		current, rotated := filepath.Join(dir, "mongod.log"), filepath.Join(dir, "mongod.log.1")
		for path, lines := range map[string][]string{
			rotated: {startLine("n1", "27017"), primary},
			current: {first, stateLine("2024-06-01T13:00:05.000Z", "SECONDARY")},
		} {
			if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		out := string(runTool(t, []string{"--no-color", "list", "--all", current, rotated}, ""))
		header, _, _ := strings.Cut(out, "\n")
		if strings.Join(strings.Fields(header), " ") != "identifier n1" || !strings.Contains(out, "SECONDARY") || !strings.Contains(out, "PRIMARY") {
			t.Errorf("%s: list:\n%s", name, out)
		}
		if out := string(runTool(t, []string{"ctx", current, rotated}, "")); strings.Count(out, `"FilePath"`) != 1 {
			t.Errorf("%s: ctx has more than one context for the node", name)
		}
	}
}

func TestReplicaSetNameCannotCarryControlCharacters(t *testing.T) {
	path := writeLog(t, "n.log", "2024-06-01T12:00:00.000+0000 I  CONTROL  [i] MongoDB starting : pid=1 port=27017 64-bit host=n1",
		"2024-06-01T12:00:01.000+0000 I  REPL     [r] New replica set config in use: { _id: \"rs\x1b[31m\u009bX\u202e\", version: 1, members: [ { _id: 0, host: \"n1:27017\" } ] }")
	for _, args := range [][]string{{"whois", "0", path}, {"whois", "n1", path}, {"whois", "--json", "n1", path}, {"ctx", path}, {"summary", path}, {"timeline", path}, {"list", "--all", path}} {
		out := string(runTool(t, append([]string{"--no-color"}, args...), ""))
		if strings.ContainsAny(out, "\x1b\u009b\u202e") {
			t.Errorf("%v printed a control character: %q", args[:1], out)
		}
	}
}

// The second log has no host name. All commands must agree on its node.
func TestUnnamedLogInAllCommands(t *testing.T) {
	config := `{"config":{"_id":"rs0","version":1,"members":[{"_id":0,"host":"n1:27017"},{"_id":1,"host":"n2:27017"},{"_id":2,"host":"n3:27017"}]}}`
	peer := func(host string) string {
		return jsonLog("2024-06-01T13:00:01.000Z", "Member is in new state", `{"hostAndPort":"`+host+`:27017","newState":"SECONDARY"}`)
	}
	self := func(host string) string {
		return jsonLog("2024-06-01T13:00:00.000Z", "Found self in config", `{"hostAndPort":"`+host+`:27017"}`)
	}
	connect := jsonLog("2024-06-01T13:00:00.000Z", "Connecting", `{"hostAndPort":"n1:27017"}`)
	named := []string{startLine("n1", "27017"), jsonLog("2024-06-01T12:00:01.000Z", "New replica set config in use", config), stateLine("2024-06-01T12:00:05.000Z", "PRIMARY")}
	state := stateLine("2024-06-01T13:00:05.000Z", "SECONDARY")
	for name, c := range map[string]struct {
		lines []string
		nodes int
		warn  bool
	}{
		"finds itself":                         {[]string{self("n1"), state}, 1, false},
		"finds itself, connects to itself":     {[]string{connect, self("n1"), state}, 1, false},
		"text":                                 {[]string{"2024-06-01T13:00:00.000+0000 I  REPL     [r] This node is n1:27017 in the config", state}, 1, false},
		"names every other member, no proof":   {[]string{peer("n2"), peer("n3"), state}, 1, true},
		"names every other member and n1":      {[]string{connect, peer("n1"), peer("n2"), peer("n3"), state}, 2, true},
		"removed from the config":              {[]string{peer("n2"), peer("n3"), jsonLog("2024-06-01T13:00:02.000Z", "This node is not a member of the config", "{}"), state}, 2, true},
		"finds itself with its domain":         {[]string{self("n1.example.com"), state}, 1, false},
		"is another member":                    {[]string{self("n2"), state}, 2, false},
		"connection line only, proves nothing": {[]string{connect, state}, 2, true},
		"nothing":                              {[]string{state}, 1, true},
		"names n1 as sync source candidate":    {[]string{jsonLog("2024-06-01T13:00:00.000Z", "Cannot select sync source", `{"syncSourceCandidate":"n1:27017"}`), state}, 2, true},
		"changes its sync source to n1":        {[]string{jsonLog("2024-06-01T13:00:00.000Z", "Changed sync source", `{"oldSyncSource":"empty","newSyncSource":"n1:27017"}`), state}, 2, true},
	} {
		dir := t.TempDir()
		first, second := filepath.Join(dir, "mongod.log"), filepath.Join(dir, "mongod.log.1")
		for path, lines := range map[string][]string{first: named, second: c.lines} {
			if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for _, args := range [][]string{{"summary", first, second}, {"summary", second, first}, {"list", "--all", first, second}, {"list", "--all", second, first}, {"ctx", first, second}} {
			var stdout, stderr bytes.Buffer
			cmd := exec.Command(toolExecutable, append([]string{"--no-version-check", "--no-color"}, args...)...)
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("%s %v: %v %s", name, args[0], err, stderr.String())
			}
			out := stdout.String()
			nodes := strings.Count(out, "State:")
			switch args[0] {
			case "list":
				header, _, _ := strings.Cut(out, "\n")
				nodes = len(strings.Fields(header)) - 1
			case "ctx":
				nodes = strings.Count(out, `"FilePath"`)
			}
			if nodes != c.nodes {
				t.Errorf("%s: %s shows %d nodes, want %d:\n%s", name, args[0], nodes, c.nodes, out)
			}
			if warned := strings.Contains(stderr.String(), "does not show which node"); warned != c.warn {
				t.Errorf("%s: %s warning: %v, want %v", name, args[0], warned, c.warn)
			}
		}
	}
}

func TestSummaryUsesTheNewestLog(t *testing.T) {
	day := func(d int, clock string) string { return fmt.Sprintf("2024-06-%02dT%s.000Z", d, clock) }
	start := func(d int) string {
		return strings.Replace(startLine("n1", "27017"), "2024-06-01T12:00:00.000Z", day(d, "00:00:00"), 1)
	}
	quiet := strings.Replace(jsonLog(day(3, "01:00:00"), "Connection accepted", `{"remote":"10.0.0.1:1"}`), `"c":"REPL"`, `"c":"NETWORK"`, 1)
	newest := []string{start(3), quiet}
	middle := []string{start(2), stateLine(day(2, "01:00:00"), "PRIMARY")}
	oldest := []string{start(1), stateLine(day(1, "01:00:00"), "SECONDARY")}
	self := func(d int) string {
		return jsonLog(day(d, "00:30:00"), "Found self in config", `{"hostAndPort":"n1:27017"}`)
	}
	unnamed := []string{self(2), stateLine(day(2, "01:00:00"), "PRIMARY")}

	for name, files := range map[string][3][]string{
		"newest has no state":          {newest, middle, oldest},
		"newest is quiet, older named": {{self(3), quiet}, unnamed, oldest},
	} {
		dir := t.TempDir()
		paths := []string{filepath.Join(dir, "mongod.log"), filepath.Join(dir, "mongod.log.1"), filepath.Join(dir, "mongod.log.2")}
		for i, lines := range files {
			if err := os.WriteFile(paths[i], []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for _, order := range [][]int{{0, 1, 2}, {2, 1, 0}, {1, 2, 0}} {
			out := string(runTool(t, []string{"--no-color", "summary", paths[order[0]], paths[order[1]], paths[order[2]]}, ""))
			if strings.Count(out, "State:") != 1 || !strings.Contains(out, "PRIMARY") {
				t.Errorf("%s, order %v:\n%s", name, order, out)
			}
		}
	}

	// An old log without events must not look like the newest one.
	dir := t.TempDir()
	oldLog, newLog := filepath.Join(dir, "a.log"), filepath.Join(dir, "b.log")
	version := func(d int, v string) string {
		return strings.Replace(jsonLog(day(d, "00:00:01"), "Build Info", `{"buildInfo":{"version":"`+v+`"}}`), `"c":"REPL"`, `"c":"CONTROL"`, 1)
	}
	details := strings.Replace(jsonLog(day(1, "00:00:00"), "Process Details", `{"port":27017,"host":"n1"}`), `"c":"REPL"`, `"c":"CONTROL"`, 1)
	for path, lines := range map[string][]string{oldLog: {details, version(1, "7.0.1")}, newLog: {start(2), version(2, "8.0.4")}} {
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if out := string(runTool(t, []string{"--no-color", "summary", newLog, oldLog}, "")); !strings.Contains(out, "8.0.4") {
		t.Errorf("version of the old log is shown:\n%s", out)
	}
}

func TestSameHostInTwoReplicaSetsIsTwoNodes(t *testing.T) {
	a := writeLog(t, "a.log", startLine("n1", "27017"), configLine("rsa", "n1"), stateLine("2024-06-01T12:00:05.000Z", "PRIMARY"))
	b := writeLog(t, "b.log", startLine("n1", "27017"), configLine("rsb", "n1"), stateLine("2024-06-01T12:00:06.000Z", "SECONDARY"))
	out := string(runTool(t, []string{"--no-color", "summary", a, b}, ""))
	if strings.Count(out, "State:") != 2 || !strings.Contains(out, "rsa") || !strings.Contains(out, "rsb") {
		t.Errorf("a node is missing:\n%s", out)
	}
}

func TestSummaryPeerOnAnotherPortIsNotTheNode(t *testing.T) {
	if sameHostPort("n1:27018", "n1:27017") || !sameHostPort("N1.example.com:27017", "n1:27017") || sameHostPort("n1.east:27017", "n1.west:27017") {
		t.Error("host:port values are not compared correctly")
	}
}

// The messages are the ones mongod 8.0 writes. The first election is lost, and the old
// primary comes back and steps down again.
func TestLostElectionThenSecondStepDownInRealWording(t *testing.T) {
	line := func(clock, component, msg, attr string) string {
		return strings.Replace(jsonLog("2024-06-01T"+clock+"Z", msg, attr), `"c":"REPL"`, `"c":"`+component+`"`, 1)
	}
	toSecondary := `{"newState":"SECONDARY","oldState":"PRIMARY"}`
	toPrimary := `{"newState":"PRIMARY","oldState":"SECONDARY"}`
	a := writeLog(t, "a.log", startLine("n1", "27017"), configLine("rs0", "n1"),
		line("12:01:00.000", "REPL", "Replica set state transition", toPrimary),
		line("12:01:01.000", "REPL", "Stepping down from primary in response to heartbeat", "{}"),
		line("12:01:01.001", "REPL", "Replica set state transition", toSecondary),
		line("12:01:09.000", "REPL", "Stepping down from primary in response to heartbeat", "{}"),
		line("12:01:09.001", "REPL", "Replica set state transition", toSecondary))
	b := writeLog(t, "b.log", startLine("n2", "27017"), configLine("rs0", "n2"),
		line("12:01:02.000", "ELECTION", "Starting an election, since we've seen no PRIMARY in election timeout period", `{"electionTimeoutPeriodMillis":10000}`),
		line("12:01:02.001", "ELECTION", "Conducting a dry run election to see if we could be elected", `{"currentTerm":1}`),
		line("12:01:02.100", "ELECTION", "VoteRequester processResponse", `{"term":1,"dryRun":true,"vote":"no"}`),
		line("12:01:02.200", "ELECTION", "Not running for primary, we received insufficient votes", "{}"),
		line("12:01:02.201", "ELECTION", "Lost election", `{"isDryRun":true}`),
		line("12:01:05.000", "ELECTION", "Starting an election, since we've seen no PRIMARY in election timeout period", `{"electionTimeoutPeriodMillis":10000}`),
		line("12:01:10.000", "ELECTION", "Starting an election, since we've seen no PRIMARY in election timeout period", `{"electionTimeoutPeriodMillis":10000}`),
		line("12:01:10.100", "ELECTION", "Dry election run succeeded, running for election", `{"newTerm":2}`),
		line("12:01:10.200", "ELECTION", "Election succeeded, assuming primary role", `{"term":2}`),
		line("12:01:10.300", "REPL", "Replica set state transition", toPrimary),
		line("12:01:11.000", "REPL", "Starting to transition to primary.", "{}"))
	var events []struct {
		Type string `json:"event_type"`
		Seq  string `json:"sequence_id"`
	}
	if err := json.Unmarshal(runTool(t, []string{"timeline", "--json", a, b}, ""), &events); err != nil {
		t.Fatal(err)
	}
	var stepDowns []string
	primary := ""
	for _, e := range events {
		if e.Type == "STEPDOWN" {
			stepDowns = append(stepDowns, e.Seq)
		}
		if e.Type == "PRIMARY_TRANSITION" {
			primary = e.Seq
		}
	}
	if len(stepDowns) != 2 || primary == "" || primary != stepDowns[1] || primary == stepDowns[0] {
		t.Errorf("step downs %q, primary %q: want the primary in the second one", stepDowns, primary)
	}
}

func TestUnnamedLogOfAnotherSetOrDomain(t *testing.T) {
	config := func(set, host string) string {
		return jsonLog("2024-06-01T12:30:00.000Z", "New replica set config in use", `{"config":{"_id":"`+set+`","version":1,"members":[{"_id":0,"host":"`+host+`:27017"}]}}`)
	}
	self := func(host string) string {
		return jsonLog("2024-06-01T12:30:01.000Z", "Found self in config", `{"hostAndPort":"`+host+`:27017"}`)
	}
	state := stateLine("2024-06-01T13:00:05.000Z", "SECONDARY")
	for name, logs := range map[string][2][]string{
		"other set, same host name": {{startLine("n1", "27017"), config("rsa", "n1"), state}, {config("rsb", "n1"), self("n1"), state}},
		"other domain":              {{startLine("n1", "27017"), config("rsa", "n1.east.com"), state}, {self("n1.west.com"), state}},
	} {
		a, b := writeLog(t, "a.log", logs[0]...), writeLog(t, "b.log", logs[1]...)
		if out := string(runTool(t, []string{"--no-color", "summary", a, b}, "")); strings.Count(out, "State:") != 2 {
			t.Errorf("%s: summary:\n%s", name, out)
		}
		if out := string(runTool(t, []string{"ctx", a, b}, "")); strings.Count(out, `"FilePath"`) != 2 {
			t.Errorf("%s: ctx does not show two nodes", name)
		}
	}
}

func TestConnectingMongosIsNotTheNode(t *testing.T) {
	slow := `{"t":{"$date":"2024-06-01T12:00:01.000Z"},"s":"I","c":"COMMAND","ctx":"conn1","msg":"Slow query","attr":{"command":{"$client":{"mongos":{"host":"router1:27017","version":"8.0.4"}}},"durationMillis":200}}`
	client := `{"t":{"$date":"2024-06-01T12:00:02.000Z"},"s":"I","c":"NETWORK","ctx":"conn1","msg":"client metadata","attr":{"doc":{"mongos":{"host":"router1:27017","version":"8.0.4"}}}}`
	main := `{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I","c":"CONTROL","ctx":"mongosMain","msg":"Build Info","attr":{}}`
	a := writeLog(t, "a.log", slow, client, stateLine("2024-06-01T12:00:05.000Z", "PRIMARY"))
	b := writeLog(t, "b.log", slow, client, stateLine("2024-06-01T12:00:09.000Z", "SECONDARY"))
	if out := string(runTool(t, []string{"--no-color", "list", "--all", a, b}, "")); strings.Contains(out, "router1") || !strings.Contains(out, "PRIMARY") || !strings.Contains(out, "SECONDARY") {
		t.Errorf("list:\n%s", out)
	}
	if out := string(runTool(t, []string{"--no-color", "summary", a, b}, "")); strings.Contains(out, "router1") || strings.Count(out, "State:") != 2 {
		t.Errorf("summary:\n%s", out)
	}
	router := writeLog(t, "mongos.log", main, client)
	if out := string(runTool(t, []string{"--no-color", "summary", router}, "")); !strings.Contains(out, "router1:27017") {
		t.Errorf("mongos has no name:\n%s", out)
	}
	if out := string(runTool(t, []string{"ctx", router}, "")); !strings.Contains(out, "router1") {
		t.Errorf("ctx: mongos has no name:\n%s", out)
	}
}

func TestSummaryAfterRestartIsNotStopped(t *testing.T) {
	stop := jsonLog("2024-06-01T12:00:03.000Z", "Now exiting", `{}`)
	restart := strings.Replace(startLine("n1", "27017"), "12:00:00", "12:00:04", 1)
	path := writeLog(t, "a.log", startLine("n1", "27017"), stop, restart, stateLine("2024-06-01T12:00:05.000Z", "PRIMARY"))
	if out := string(runTool(t, []string{"--no-color", "summary", path}, "")); strings.Contains(out, "stopped") {
		t.Errorf("a running node is shown as stopped:\n%s", out)
	}
}

func TestOneNodeWithTwoSpellings(t *testing.T) {
	log := func(host, hour, state string) string {
		return writeLog(t, "mongod.log", strings.Replace(startLine(host, "27017"), "T12:", "T"+hour+":", 1), stateLine("2024-06-01T"+hour+":00:05.000Z", state))
	}
	count := func(want int, paths ...string) {
		t.Helper()
		if out := string(runTool(t, append([]string{"--no-color", "summary"}, paths...), "")); strings.Count(out, "State:") != want {
			t.Errorf("summary: want %d nodes:\n%s", want, out)
		}
	}
	for _, host := range []string{"n1.example.com", "N1"} {
		a, b := log("n1", "12", "PRIMARY"), log(host, "13", "SECONDARY")
		for _, paths := range [][]string{{a, b}, {b, a}} {
			count(1, paths...)
			out := string(runTool(t, append([]string{"--no-color", "list", "--all"}, paths...), ""))
			if header, _, _ := strings.Cut(out, "\n"); len(strings.Fields(header)) != 2 {
				t.Errorf("list: want one node:\n%s", out)
			}
			if out := string(runTool(t, append([]string{"ctx"}, paths...), "")); strings.Count(out, `"FilePath"`) != 1 {
				t.Errorf("ctx: want one node:\n%s", out)
			}
		}
	}
	count(2, log("n1.east.com", "12", "PRIMARY"), log("n1.west.com", "13", "SECONDARY"))
	count(3, log("n1", "11", "PRIMARY"), log("n1.east.com", "12", "PRIMARY"), log("n1.west.com", "13", "SECONDARY"))
	count(2, log("n1", "12", "PRIMARY"), writeLog(t, "mongod.log", startLine("n1.example.com", "27017"), stateLine("2024-06-01T12:00:09.000Z", "SECONDARY")))
}

func TestIPv6Node(t *testing.T) {
	config := jsonLog("2024-06-01T12:00:01.000Z", "New replica set config in use", `{"config":{"_id":"rs0","version":1,"members":[{"_id":0,"host":"[fd00::1]:27017"},{"_id":1,"host":"[fd00::2]:27017"}]}}`)
	self := jsonLog("2024-06-01T12:00:02.000Z", "Found self in config", `{"hostAndPort":"[fd00::1]:27017"}`)
	for name, lines := range map[string][]string{
		"from the config": {config, self, stateLine("2024-06-01T12:00:05.000Z", "PRIMARY")},
		"in brackets":     {startLine("[fd00::1]", "27017"), stateLine("2024-06-01T12:00:05.000Z", "PRIMARY")},
		"bare":            {startLine("fd00::1", "27017"), stateLine("2024-06-01T12:00:05.000Z", "PRIMARY")},
		"4.2 text": {
			"2024-06-01T12:00:00.000+0000 I  CONTROL  [initandlisten] MongoDB starting : pid=1 port=27017 dbpath=/d 64-bit host=fd00::1",
			"2024-06-01T12:00:05.000+0000 I  REPL     [x] transition to PRIMARY from SECONDARY",
		},
	} {
		path := writeLog(t, "a.log", lines...)
		if out := string(runTool(t, []string{"--no-color", "summary", path}, "")); !strings.Contains(out, "  [fd00::1]\n") || !strings.Contains(out, " [fd00::1]:27017\n") {
			t.Errorf("%s: summary:\n%s", name, out)
		}
		if out := string(runTool(t, []string{"--no-color", "list", "--all", path}, "")); name != "from the config" && !strings.Contains(out, "[fd00::1] ") {
			t.Errorf("%s: list:\n%s", name, out)
		}
	}
	path := writeLog(t, "a.log", config, self)
	for _, search := range []string{"fd00::2", "[fd00::2]", "[fd00::2]:27017", "1"} {
		if out := string(runTool(t, []string{"--no-color", "whois", search, path}, "")); !strings.Contains(out, "[fd00::2]") || strings.Contains(out, "fd00::1") {
			t.Errorf("whois %s:\n%s", search, out)
		}
	}
}

func TestListAndCtxShowTheNodesOfSummary(t *testing.T) {
	log := func(host, second string, more ...string) []string {
		return append([]string{startLine(host, "27017")}, append(more, stateLine("2024-06-01T12:00:"+second+".000Z", "SECONDARY"))...)
	}
	config := func(set string) string {
		return jsonLog("2024-06-01T12:00:01.000Z", "New replica set config in use", `{"config":{"_id":"`+set+`","version":1,"members":[{"_id":0,"host":"n1:27017"}]}}`)
	}
	self := func(host string) []string {
		return []string{jsonLog("2024-06-01T13:00:00.000Z", "Found self in config", `{"hostAndPort":"`+host+`:27017"}`), stateLine("2024-06-01T13:00:05.000Z", "SECONDARY")}
	}
	for name, c := range map[string]struct {
		logs    [][]string
		columns string
	}{
		"overlapping logs": {[][]string{log("n1", "05"), log("n1.example.com", "03")}, "n1.example.com:27017 n1:27017"},
		"two domains":      {[][]string{log("n1.east.com", "05"), log("n1.west.com", "03")}, "n1.east.com:27017 n1.west.com:27017"},
		"two replica sets": {[][]string{log("n1", "05", config("rsa")), log("n1", "03", config("rsb"))}, "rsa/n1:27017 rsb/n1:27017"},
		"missing domain":   {[][]string{log("n1", "05"), self("n1.example.com")}, "n1"},
		"IPv6 no brackets": {[][]string{log("[::1]", "05"), self("::1")}, "[::1]"},
	} {
		a, b := writeLog(t, "a.log", c.logs[0]...), writeLog(t, "b.log", c.logs[1]...)
		want := len(strings.Fields(c.columns))
		for _, paths := range [][]string{{a, b}, {b, a}} {
			if out := string(runTool(t, append([]string{"--no-color", "summary"}, paths...), "")); strings.Count(out, "State:") != want {
				t.Errorf("%s: summary: want %d nodes:\n%s", name, want, out)
			}
			out := string(runTool(t, append([]string{"--no-color", "list", "--all"}, paths...), ""))
			header, _, _ := strings.Cut(out, "\n")
			if got := strings.Join(strings.Fields(header)[1:], " "); got != c.columns {
				t.Errorf("%s: list: got columns %q, want %q", name, got, c.columns)
			}
			if strings.Count(out, "  SECONDARY") != 2 {
				t.Errorf("%s: list lost an event:\n%s", name, out)
			}
			if out := string(runTool(t, append([]string{"ctx"}, paths...), "")); strings.Count(out, `"FilePath"`) != want {
				t.Errorf("%s: ctx: want %d nodes", name, want)
			}
		}
	}
}

func TestListKeepsEveryRotatedLog(t *testing.T) {
	state := func(hour, state string) string {
		return strings.Replace(startLine("n1", "27017"), "T12:", "T"+hour+":", 1) + "\n" + stateLine("2024-06-01T"+hour+":00:05.000Z", state)
	}
	dir := filepath.Dir(writeLog(t, "mongod.log", state("14", "PRIMARY")))
	paths := []string{filepath.Join(dir, "mongod.log"), filepath.Join(dir, "mongod.log.1"), filepath.Join(dir, "mongod.log.2")}
	for i, text := range []string{state("13", "SECONDARY"), state("12", "RECOVERING")} {
		if err := os.WriteFile(paths[i+1], []byte(text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, order := range [][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
		for _, mode := range [][]string{nil, {"--merge-by-directory"}} {
			args := append(append([]string{"--no-color"}, mode...), "list", "--all", paths[order[0]], paths[order[1]], paths[order[2]])
			out := string(runTool(t, args, ""))
			for _, want := range []string{"PRIMARY", "SECONDARY", "RECOVERING"} {
				if !strings.Contains(out, want) {
					t.Errorf("order %v %v: %s is missing:\n%s", order, mode, want, out)
				}
			}
		}
	}
}

func TestServersWithTheSameHostPort(t *testing.T) {
	self := func(second, host string) string {
		return jsonLog("2024-06-01T12:00:0"+second+".000Z", "Found self in config", `{"hostAndPort":"`+host+`:27017"}`)
	}
	set := func(name string) string {
		return jsonLog("2024-06-01T12:00:01.000Z", "New replica set config in use", `{"config":{"_id":"`+name+`","version":1,"members":[{"_id":0,"host":"n1:27017"}]}}`)
	}
	state, late := stateLine("2024-06-01T12:00:05.000Z", "PRIMARY"), stateLine("2024-06-01T13:00:05.000Z", "SECONDARY")
	start, lateStart := startLine("n1", "27017"), strings.Replace(startLine("n1", "27017"), "T12:", "T13:", 1)
	for name, c := range map[string]struct {
		logs [][]string
		want int
	}{
		"pods of two namespaces":        {[][]string{{start, self("2", "n1.prod.svc"), state}, {start, self("2", "n1.test.svc"), state}}, 2},
		"cloned machines":               {[][]string{{start, self("2", "10.0.0.1"), state}, {start, self("2", "10.0.0.2"), state}}, 2},
		"localhost, one without a name": {[][]string{{start, self("2", "localhost"), state}, {self("1", "localhost"), state}}, 2},
		"log that fits two sets":        {[][]string{{start, set("rsa"), state}, {start, set("rsb"), state}, {lateStart, late}}, 3},
	} {
		var paths []string
		for _, lines := range c.logs {
			paths = append(paths, writeLog(t, "mongod.log", lines...))
		}
		for range paths {
			paths = append(paths[1:], paths[0])
			if out := string(runTool(t, append([]string{"--no-color", "summary"}, paths...), "")); strings.Count(out, "State:") != c.want {
				t.Errorf("%s: summary: want %d nodes:\n%s", name, c.want, out)
			}
			out := string(runTool(t, append([]string{"--no-color", "list", "--all"}, paths...), ""))
			header, _, _ := strings.Cut(out, "\n")
			if len(strings.Fields(header)) != c.want+1 || strings.Count(out, "  PRIMARY")+strings.Count(out, "  SECONDARY") != len(paths) {
				t.Errorf("%s: list: want %d nodes and %d states:\n%s", name, c.want, len(paths), out)
			}
		}
	}
}

func TestMigrationsAreMatchedByChunkRange(t *testing.T) {
	bounds := func(low, high string) string { return `"min":{"city":"` + low + `"},"max":{"city":"` + high + `"}` }
	one, two := bounds("New Delhi", "New York"), bounds("New York", "Paris")
	start := func(second, r string) string {
		return jsonLog("2024-06-01T12:00:0"+second+".000Z", "Starting chunk migration donation", `{"requestParameters":{"_shardsvrMoveRange":"db.a",`+r+`}}`)
	}
	commit := func(second, r string) string {
		return jsonLog("2024-06-01T12:00:0"+second+".000Z", "About to log metadata event", `{"namespace":"changelog","event":{"what":"moveChunk.commit","ns":"db.a","details":{`+r+`}}}`) + "\n" +
			jsonLog("2024-06-01T12:00:0"+second+".500Z", "Migration succeeded and updated collection placement version", `{"namespace":"db.a"}`)
	}
	own := func(second, r string) string {
		return jsonLog("2024-06-01T12:00:0"+second+".000Z", "Migration committed", `{"namespace":"db.a",`+r+`}`)
	}
	cut := func(lines string, n int) string { return strings.Split(lines, "\n")[n] }
	text := func(second, r string) string {
		return jsonLog("2024-06-01T12:00:0"+second+".000Z", "Starting chunk migration donation", `{"requestParameters":"ns: db.a, [`+r+`), fromShard: s0, toShard: s1"}`)
	}
	for name, c := range map[string]struct {
		lines []string
		want  string // the sequence of each start and end, by first use
	}{
		"ends in order":          {[]string{start("1", one), start("2", two), commit("3", one), commit("4", two)}, "0101"},
		"ends in other order":    {[]string{start("1", one), start("2", two), commit("3", two), commit("4", one)}, "0110"},
		"range on the end":       {[]string{start("1", one), start("2", two), own("3", two), own("4", one)}, "0110"},
		"first end is missing":   {[]string{start("1", one), start("2", two), commit("4", two)}, "-00"},
		"one after the other":    {[]string{start("1", one), commit("2", one), start("3", two), commit("4", two)}, "0011"},
		"same range, first lost": {[]string{start("1", one), start("2", one), commit("4", one)}, "-00"},
		"both commits first":     {[]string{start("1", one), start("2", two), cut(commit("3", one), 0), cut(commit("4", two), 0), cut(commit("5", one), 1), cut(commit("6", two), 1)}, "0101"},
		"4.4 text request":       {[]string{text("1", `{ city: \"New Delhi\" }, { city: \"New York\" }`), text("2", `{ city: \"New York\" }, { city: \"Paris\" }`), commit("3", two), commit("4", one)}, "0110"},
		"text value differs":     {[]string{text("1", "{ city: new Date(1) }, { city: new Date(2) }"), commit("3", one)}, "00"},
	} {
		for _, mode := range [][]string{nil, {"--full-scan"}} {
			lines := strings.ReplaceAll(strings.Join(c.lines, "\n"), `"c":"REPL"`, `"c":"MIGRATE"`)
			args := append([]string{"timeline", "--json"}, append(mode, writeLog(t, "a.log", lines))...)
			var events []struct {
				EventType  string `json:"event_type"`
				SequenceID string `json:"sequence_id"`
			}
			if err := json.Unmarshal(runTool(t, args, ""), &events); err != nil {
				t.Fatal(err)
			}
			ids, got := map[string]int{}, ""
			for _, e := range events {
				if e.EventType != "CHUNK_MIGRATION" {
					continue
				}
				if e.SequenceID == "" {
					got += "-"
					continue
				}
				if _, ok := ids[e.SequenceID]; !ok {
					ids[e.SequenceID] = len(ids)
				}
				got += fmt.Sprint(ids[e.SequenceID])
			}
			if got != c.want {
				t.Errorf("%s %v: got %s, want %s", name, mode, got, c.want)
			}
		}
	}
}

func TestTwoRotatedLogsWithoutAName(t *testing.T) {
	first := writeLog(t, "mongod.log.1", stateLine("2024-06-01T12:00:05.000Z", "PRIMARY"))
	second := filepath.Join(filepath.Dir(first), "mongod.log")
	if err := os.WriteFile(second, []byte(stateLine("2024-06-01T13:00:05.000Z", "SECONDARY")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := string(runTool(t, []string{"--no-color", "summary", second, first}, "")); strings.Count(out, "State:") != 1 {
		t.Errorf("summary:\n%s", out)
	}
	out := string(runTool(t, []string{"--no-color", "list", "--all", second, first}, ""))
	if header, _, _ := strings.Cut(out, "\n"); len(strings.Fields(header)) != 2 || !strings.Contains(out, "PRIMARY") || !strings.Contains(out, "SECONDARY") {
		t.Errorf("list:\n%s", out)
	}
	if out := string(runTool(t, []string{"ctx", second, first}, "")); strings.Count(out, `"FilePath"`) != 1 {
		t.Errorf("ctx does not show one node")
	}
}
