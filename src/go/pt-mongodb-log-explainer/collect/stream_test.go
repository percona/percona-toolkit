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

package collect

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestGrepPathRewritesLeadingDash(t *testing.T) {
	if got := GrepPath("-n.log"); got != "./-n.log" {
		t.Fatalf("GrepPath = %q", got)
	}
	if got := GrepPath("node.log"); got != "node.log" {
		t.Fatalf("GrepPath changed a normal path: %q", got)
	}
}

func TestCheckGrepCmdAllowsOnlyGrep(t *testing.T) {
	if err := CheckGrepCmd("/usr/bin/grep"); err != nil {
		t.Fatal(err)
	}
	if err := CheckGrepCmd("ggrep"); err != nil {
		t.Fatal(err)
	}
	if err := CheckGrepCmd("/bin/sh"); err == nil {
		t.Fatal("expected rejection of a non-grep command")
	}
}

func TestCheckLogFileRejectsDirectoryAndAcceptsRegularFile(t *testing.T) {
	dir := t.TempDir()
	if err := CheckLogFile(dir); err == nil {
		t.Fatal("expected directory rejection")
	}
	path := filepath.Join(dir, "mongod.log")
	if err := os.WriteFile(path, []byte("line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckLogFile(path); err != nil {
		t.Fatal(err)
	}
}

func TestCheckLogFileAcceptsPipe(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	path := fmt.Sprintf("/dev/fd/%d", r.Fd())
	if _, err := os.Stat(path); err != nil {
		t.Skip("/dev/fd is not available")
	}
	if err := CheckLogFile(path); err != nil {
		t.Fatal(err)
	}
}
