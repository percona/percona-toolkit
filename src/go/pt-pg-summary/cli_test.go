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

package main

import (
	"bytes"
	"context"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type toolRun struct {
	*exec.Cmd
	stdout, stderr bytes.Buffer
	tmp            string
}

func newToolRun(t *testing.T, args ...string) *toolRun {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	t.Cleanup(cancel)
	r := &toolRun{tmp: t.TempDir()}
	r.Cmd = exec.CommandContext(ctx, "../../../bin/"+toolname, append([]string{"--config", "", "--no-version-check"}, args...)...)
	r.Env = append(os.Environ(), "TMPDIR="+r.tmp)
	r.Stdout, r.Stderr = &r.stdout, &r.stderr
	return r
}

func runTool(t *testing.T, args ...string) *toolRun {
	t.Helper()
	r := newToolRun(t, args...)
	_ = r.Run()
	return r
}

func (r *toolRun) checkEnd(t *testing.T, wantCode int, wantStderr string) {
	t.Helper()
	if got := r.ProcessState.ExitCode(); got != wantCode {
		t.Errorf("exit code %d, want %d", got, wantCode)
	}
	if got := r.stderr.String(); !regexp.MustCompile(wantStderr).MatchString(got) {
		t.Errorf("STDERR %q, want %q", got, wantStderr)
	}
	if left, err := os.ReadDir(r.tmp); err != nil || len(left) > 0 {
		t.Errorf("left in the temporary directory: %v %v", left, err)
	}
}

func TestFailedRun(t *testing.T) {
	used := t.TempDir()
	file := filepath.Join(used, "settings")
	require.NoError(t, os.WriteFile(file, []byte("old"), 0o600))
	damaged := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(damaged, "pt-summary-internal"), 0o700))
	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{"connection refused", nil, `^time=\S+ level=error msg="Cannot connect to the database: [^\n]+\n$`},
		{"verbose", []string{"--verbose"}, `level=info msg="Connecting to .* user='u' password=\*+ .*\n.*level=error`},
		{"no terminal for the password", []string{"--password"}, `^Password: time=\S+ level=error msg="Cannot read the password: [^\n]+\n$`},
		{"no samples directory", []string{"--read-samples", filepath.Join(used, "x")}, `^time=\S+ level=error msg="Cannot read the samples: [^\n]+\n$`},
		{"not a samples directory", []string{"--read-samples", used}, `^time=\S+ level=error msg="Cannot read the samples: [^\n]+: no such file or directory"\n$`},
		{"unreadable samples", []string{"--read-samples", damaged}, `^time=\S+ level=error msg="Cannot read the samples: [^\n]+\n$`},
		{"save to a used directory", []string{"--save-samples", used}, `^time=\S+ level=error msg="--save-samples directory isn't empty, halting"\n$`},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := runTool(t, append([]string{"--host", "127.0.0.1", "--port", "1", "--username", "u", "--password", "s3cr3t"}, test.args...)...)
			r.checkEnd(t, 1, test.want)
			if r.stdout.Len() > 0 || strings.Contains(r.stderr.String(), "s3cr3t") {
				t.Errorf("STDOUT:\n%s\nSTDERR:\n%s", r.stdout.String(), r.stderr.String())
			}
		})
	}
	if b, err := os.ReadFile(file); string(b) != "old" {
		t.Errorf("%s: %q, %v", file, b, err)
	}
}

func TestSignalRemovesTemporaryDirectory(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			if signal.Ignored(sig) {
				t.Skip("ignored by the parent process")
			}
			l, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			defer l.Close()
			require.NoError(t, l.(*net.TCPListener).SetDeadline(time.Now().Add(10*time.Second)))
			host, port, _ := net.SplitHostPort(l.Addr().String())
			r := newToolRun(t, "--host", host, "--port", port)
			require.NoError(t, r.Start())
			conn, err := l.Accept()
			require.NoError(t, err)
			defer conn.Close()
			if made, _ := os.ReadDir(r.tmp); len(made) != 1 {
				t.Errorf("temporary directories during the run: %v, want 1", made)
			}
			r.Process.Signal(sig)
			_ = r.Wait()
			r.checkEnd(t, 1, `^$`)
		})
	}
}

func TestClosedStderr(t *testing.T) {
	read, write, err := os.Pipe()
	require.NoError(t, err)
	r := newToolRun(t, "--host", "127.0.0.1", "--port", "1", "--verbose")
	r.Stderr = write
	require.NoError(t, read.Close())
	_ = r.Run()
	r.checkEnd(t, 1, `^$`)
}

func TestReadLimit(t *testing.T) {
	conn, server := net.Pipe()
	defer server.Close()
	_, err := limitedConn{conn, 10 * time.Millisecond}.Read(make([]byte, 1))
	require.ErrorIs(t, err, os.ErrDeadlineExceeded)
}
