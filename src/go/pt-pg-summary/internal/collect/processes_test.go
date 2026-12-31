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
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestListProcesses(t *testing.T) {
	pids := map[string]int32{}
	for _, name := range []string{"/usr/bin/patroni", "repmgrd"} {
		cmd := exec.Command("/bin/sh", "-c", "echo $$; read x", "sh", "--password=s3cret")
		cmd.Args[0] = name
		proc, _ := startProcess(t, cmd)
		pids[name] = proc.Pid
	}
	rows, _, patroni, _ := listProcesses()
	var saved []string
	for i := range rows.Rows {
		saved = append(saved, *rows.Get(i, "cmdline"))
	}
	if all := "\n" + strings.Join(saved, "\n"); !strings.Contains(all, "\nrepmgrd -c echo $$; read x sh --password=xxx") || strings.Contains(all, "s3cret") {
		t.Errorf("processes:\n%s", all)
	}
	if !slices.ContainsFunc(patroni, func(hp hostProcess) bool { return hp.proc.Pid == pids["/usr/bin/patroni"] }) {
		t.Error("Patroni not found")
	}
}
