// This program is copyright 2018-2026 Percona LLC and/or its affiliates.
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
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/alecthomas/kong"
	"github.com/stretchr/testify/require"

	"github.com/percona/percona-toolkit/src/go/lib/config"
)

func TestCollect(t *testing.T) {
}

func TestCollectFlags(t *testing.T) {
	oldArgs := os.Args
	t.Cleanup(func() { os.Args = oldArgs })
	os.Args = []string{
		toolname, "--no-version-check", "collect",
		"--no-collect", "--no-sanitize-queries", "--encrypt-password", "pw",
		"--config-file", filepath.Join(t.TempDir(), "my.cnf"),
		"--extra-cmd", "echo a,b", "--include-dir", "~/a,b",
	}

	var opts cliOptions
	_, _, err := config.Setup(toolname, &opts, kong.Vars{"default_temp_dir": t.TempDir(), "version": ""})
	require.NoError(t, err)

	u, err := user.Current()
	require.NoError(t, err)

	c := opts.CollectCommand
	require.False(t, c.Collect)
	require.True(t, c.Sanitize)
	require.True(t, c.Encrypt)
	require.True(t, c.SanitizeHostnames)
	require.False(t, c.SanitizeQueries)
	require.True(t, c.RemoveTempFiles)
	require.Equal(t, []string{"echo a,b"}, c.AdditionalCmds)
	require.Equal(t, []string{filepath.Join(u.HomeDir, "a,b")}, c.IncludeDirs)
}

// semVerRE is the SemVer pattern from https://semver.org (RE2-compatible
// variant), used to validate the version line printed by --version.
const semVerRE = `(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)` +
	`(?:-(?:(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*)(?:\.(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*))*))?` +
	`(?:\+(?:[0-9a-zA-Z-]+(?:\.[0-9a-zA-Z-]+)*))?`

/*
Option --version
*/
func TestVersionOption(t *testing.T) {
	out, err := exec.Command("../../../bin/"+toolname, "--version").Output()
	if err != nil {
		t.Errorf("error executing %s --version: %s", toolname, err.Error())
	}
	// We are using MustCompile here, because hard-coded RE should not fail
	re := regexp.MustCompile(toolname + `\n.*Version v?` + semVerRE + `\n`)
	if !re.Match(out) {
		t.Errorf("%s --version returns wrong result:\n%s", toolname, out)
	}
}
