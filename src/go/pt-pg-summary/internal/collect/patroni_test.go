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
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/shirou/gopsutil/process"
	"github.com/stretchr/testify/require"

	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/samples"
)

func TestCollectPatroni(t *testing.T) {
	api := func(status int, tls bool, cluster string) string {
		s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			fmt.Fprint(w, r.URL.Path, " ", cluster)
		}))
		if tls {
			s.StartTLS()
		} else {
			s.Start()
		}
		t.Cleanup(s.Close)
		return s.Listener.Addr().String()
	}
	confDir := t.TempDir()
	patroni := func(name, config string) hostProcess {
		file := filepath.Join(confDir, name, "patroni.yml")
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o700))
		require.NoError(t, os.WriteFile(file, []byte(config), 0o600))
		return hostProcess{proc: self, ppid: 1, cmdline: []string{"python3", "/usr/bin/patroni", file}}
	}
	config := func(rest, listen, dataDir string) string {
		return fmt.Sprintf("restapi: {listen: '%s'}\npostgresql: {listen: '%s', data_dir: %s}\n", rest, listen, dataDir)
	}
	mainAPI, otherAPI := api(200, false, "main"), api(200, false, "other")
	_, port, _ := strings.Cut(mainAPI, ":")
	own := patroni("own", config(mainAPI, "127.0.0.1,192.0.2.10:5432", "/data/main"))
	otherPort := patroni("port", config(otherAPI, "0.0.0.0:5433", "/data/main"))
	otherDir := patroni("dir", config(otherAPI, "0.0.0.0:5432", "/data/other"))
	pipe := patroni("pipe", "")
	require.NoError(t, os.Remove(pipe.cmdline[2]))
	require.NoError(t, syscall.Mkfifo(pipe.cmdline[2], 0o600))
	unreadable := hostProcess{proc: self, ppid: 1, cmdline: []string{"patroni", "/nonexistent"}}
	hidden := hostProcess{proc: &process.Process{Pid: math.MaxInt32}, ppid: 1, cmdline: []string{"patroni"}}
	withEnv := func(env ...string) *process.Process {
		cmd := exec.Command("/bin/sh", "-c", "echo $$; read x")
		cmd.Env, cmd.Dir = env, confDir
		proc, _ := startProcess(t, cmd)
		return proc
	}
	child := own
	child.proc, child.ppid = withEnv(), self.Pid
	directory := patroni("split", "postgresql: {listen: '*:5432'}\n")
	directory.proc, directory.cmdline = withEnv(), []string{"patroni", "split"}
	require.NoError(t, os.WriteFile(filepath.Join(confDir, "split", "restapi.yaml"), []byte("restapi: {listen: '"+mainAPI+"'}\n"), 0o600))
	inEnv := patroni("env", config(otherAPI, "*:5433", "/data/other"))
	inEnv.proc = withEnv("PATRONI_RESTAPI_LISTEN="+api(200, true, "main"), "PATRONI_RESTAPI_CERTFILE=/server.pem",
		"PATRONI_POSTGRESQL_LISTEN=*:5432", "PATRONI_POSTGRESQL_DATA_DIR=/data/main")
	inVariable := hostProcess{ppid: 1, cmdline: []string{"python3", "/usr/bin/patroni"}}
	inVariable.proc = withEnv("PATRONI_CONFIGURATION="+config(mainAPI, "*:5432", "/data/main"), "PATRONI_RESTAPI_LISTEN="+otherAPI)
	for _, test := range []struct {
		name  string
		procs []hostProcess
		want  string
	}{
		{"one of three clusters", []hostProcess{otherPort, otherDir, own}, "/cluster main"},
		{"other clusters only", []hostProcess{otherPort, otherDir}, ""},
		{"two for one server", []hostProcess{own, own}, "error: 2 Patroni processes, cannot tell which one manages the server\n"},
		{"first process of a container and its child", []hostProcess{own, child}, "/cluster main"},
		{"unreadable configuration of another one", []hostProcess{unreadable, own}, "/cluster main"},
		{"unreadable configuration", []hostProcess{unreadable}, fmt.Sprintf("error: cannot read the Patroni configuration: open /proc/%d/root/nonexistent: no such file or directory\n", self.Pid)},
		{"unreadable environment", []hostProcess{hidden}, "error: cannot read the Patroni configuration: open /proc/2147483647/environ: no such file or directory\n"},
		{"configuration is a pipe", []hostProcess{pipe}, "error: cannot read the Patroni configuration: not a regular file\n"},
		{"invalid configuration", []hostProcess{patroni("bad", "a: [\npassword: secret\n")}, "error: cannot parse the Patroni configuration\n"},
		{"configuration directory", []hostProcess{directory}, "/cluster main"},
		{"environment wins over the file", []hostProcess{inEnv}, "/cluster main"},
		{"configuration in a variable", []hostProcess{inVariable}, "/cluster main"},
		{"API on all addresses", []hostProcess{patroni("all", config("*:"+port, "*:5432", "/data/main"))}, "/cluster main"},
		{"API on all IPv6 addresses", []hostProcess{patroni("all6", config(":::"+port, "*:5432", "/data/main"))}, "/cluster main"},
		{"TLS", []hostProcess{patroni("tls", "restapi: {listen: '"+api(200, true, "main")+"', certfile: /server.pem}\n")}, "/cluster main"},
		{"API error", []hostProcess{patroni("503", config(api(503, false, "main"), "*:5432", "/data/main"))}, "error: GET /cluster returned 503 Service Unavailable\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir, err := samples.Create(t.TempDir())
			require.NoError(t, err)
			collectPatroni(dir, test.procs, ServerInfo{DataDir: "/data/main", Port: 5432}, postmasterInfo{pid: os.Getpid()})
			if got, _ := dir.ReadRaw("patroni"); string(got) != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
	otherContainer := patroniProcess{root: confDir}
	if got := otherContainer.manages(ServerInfo{DataDir: "/data/main", Port: 5432}, postmasterInfo{pid: os.Getpid()}); got != no {
		t.Errorf("Patroni in another container: %v", got)
	}
	if host, port := patroniAddress("192.0.2.5:8009"); host != "192.0.2.5" || port != "8009" {
		t.Errorf("API on a network address: %s %s", host, port)
	}
}
