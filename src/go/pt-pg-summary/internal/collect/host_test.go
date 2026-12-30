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
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/shirou/gopsutil/process"
	"github.com/stretchr/testify/require"

	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/samples"
)

var self = &process.Process{Pid: int32(os.Getpid())}

func startProcess(t *testing.T, cmd *exec.Cmd) (*process.Process, int) {
	t.Helper()
	stdin, err1 := cmd.StdinPipe()
	stdout, err2 := cmd.StdoutPipe()
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		stdin.Close()
		_ = cmd.Wait()
	})
	var pid int
	_, err := fmt.Fscanln(stdout, &pid)
	require.NoError(t, err)
	return &process.Process{Pid: int32(cmd.Process.Pid)}, pid
}

func copyShell(t *testing.T, shell string) string {
	t.Helper()
	b, err := os.ReadFile(shell)
	require.NoError(t, err)
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	path := filepath.Join(tmp, "postgres")
	require.NoError(t, os.WriteFile(path, b, 0o700))
	return path
}

func TestDecideLocality(t *testing.T) {
	postgres := copyShell(t, "/bin/sh")
	start := func() (int32, int) {
		pm, backend := startProcess(t, exec.Command(postgres, "-c", postgres+` -c 'echo $$; read x'; :`))
		return pm.Pid, backend
	}
	begin := time.Now().Unix()
	now, later := strconv.FormatInt(begin, 10), strconv.FormatInt(begin+60, 10)
	first, firstBackend := start()
	second, secondBackend := start()
	_, pms, _, listed := listProcesses()
	const socket, network = "/run/postgresql", "db2.example.com"
	for _, test := range []struct {
		name      string
		host      string
		backend   int
		started   *string
		listed    bool
		container bool
		want      string
		wantPID   int32
	}{
		{"first of two servers", network, firstBackend, &now, listed, false, "local", first},
		{"second of two servers in the container of the tool", socket, secondBackend, &now, listed, true, "local", second},
		{"hidden start of the session", network, firstBackend, nil, listed, false, "local", first},
		{"backend with the same PID on another host", network, firstBackend, &later, true, false, "remote", 0},
		{"socket forwarded to another host", socket, 1, &now, true, false, "remote", 0},
		{"socket forwarded into a container", socket, 1, &now, true, true, "unknown", 0},
		{"hidden start of a session on another host", network, 1, nil, true, false, "unknown", 0},
		{"hidden processes", network, 1, &now, false, false, "unknown", 0},
		{"hidden processes and a Unix socket", network + "," + socket, 1, &now, false, false, "local", 0},
		{"server details not collected", network, 0, &now, true, false, "unknown", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			backend := strconv.Itoa(test.backend)
			srv := serverInfo(map[string]*samples.Rows{
				"server": {Columns: []string{"backend_pid", "backend_start_epoch"}, Rows: [][]*string{{&backend, test.started}}},
			}, "5432", test.host)
			srv.Connected = time.Unix(begin, 0)
			var pid int32
			found := sessionPostmasters(srv, pms)
			if len(found) == 1 {
				pid = found[0].proc.Pid
			}
			if got, reason := decideLocality(srv, found, test.listed, test.container); got != test.want || pid != test.wantPID {
				t.Errorf("got %s (%s), postmaster %d, want %s, %d", got, reason, pid, test.want, test.wantPID)
			}
		})
	}

	twin := func(port int, dataDir string) *postmaster {
		return &postmaster{children: []*process.Process{{Pid: int32(firstBackend)}}, dataDir: dataDir, pf: &samples.PidFile{Port: port}}
	}
	srv := ServerInfo{Port: 5432, DataDir: "/data", BackendPID: firstBackend, Connected: time.Unix(begin, 0)}
	own := twin(5432, "/data")
	if got := sessionPostmasters(srv, []*postmaster{twin(5433, "/data"), twin(5432, "/other"), own}); len(got) != 1 || got[0] != own {
		t.Errorf("backends with the same PID in three containers: %d servers match", len(got))
	}
	if got := sessionPostmasters(srv, []*postmaster{own, twin(5432, "/data")}); len(got) != 2 {
		t.Errorf("containers with the same port and directory: %d servers match, want 2", len(got))
	}
}

func TestNewPostmaster(t *testing.T) {
	dataDir, confDir := t.TempDir(), t.TempDir()
	pidFile := filepath.Join(dataDir, "postmaster.pid")
	for _, test := range []struct {
		name, cwd string
		args      []string
		pid       int
		want      string
	}{
		{"image without -D", dataDir, []string{"postgres"}, os.Getpid(), dataDir},
		{"-D is the configuration directory", dataDir, []string{"postgres", "-D", confDir}, os.Getpid(), dataDir},
		{"pid file of another process", "/", []string{"postgres", "-D", dataDir}, os.Getppid(), ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Chdir(test.cwd)
			b := fmt.Sprintf("%d\n%s\n1000\n1\n/tmp\n", test.pid, dataDir)
			require.NoError(t, os.WriteFile(pidFile, []byte(b), 0o600))
			pm := newPostmaster(self, test.args)
			got := ""
			if pm.pf != nil {
				got = pm.dataDir
			}
			if got != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}

	require.NoError(t, os.Remove(pidFile))
	require.NoError(t, syscall.Mkfifo(pidFile, 0o600))
	require.Nil(t, newPostmaster(self, []string{"postgres", "-D", dataDir}).pf)

	for status, want := range map[string]int{"NSpid:\t4321\t17\t1\n": 1, "Pid:\t4321\n": 4321} {
		require.NoError(t, os.WriteFile(filepath.Join(confDir, "status"), []byte("Name:\tpostgres\n"+status), 0o600))
		if got := namespacePID(confDir, 4321); got != want {
			t.Errorf("%q: got %d, want %d", status, got, want)
		}
	}
}

func TestExecutableReplacedOnDisk(t *testing.T) {
	path := copyShell(t, "/bin/bash")
	proc, _ := startProcess(t, exec.Command(path, "-c", "echo $$; read x"))
	pm := &postmaster{proc: proc}
	require.NoError(t, os.Remove(path))
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\necho upgraded\n"), 0o700))
	if got, want := string(executable(pm)), path+" (deleted)\nGNU bash"; !strings.HasPrefix(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	pm.proc = &process.Process{Pid: math.MaxInt32}
	if got, want := string(executable(pm)), "error: no such file or directory\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
