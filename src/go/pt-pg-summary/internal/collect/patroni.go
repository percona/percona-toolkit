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
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	log "github.com/sirupsen/logrus"
	"gopkg.in/yaml.v2"

	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/samples"
)

const patroniMaxBody = 4 << 20

type check int

const (
	cannot check = iota
	no
	yes
)

type patroniConfig struct {
	RestAPI struct {
		Listen   string `yaml:"listen"`
		CertFile string `yaml:"certfile"`
	} `yaml:"restapi"`
	PostgreSQL struct {
		Listen  string `yaml:"listen"`
		DataDir string `yaml:"data_dir"`
	} `yaml:"postgresql"`
}

type patroniProcess struct {
	pid    int
	root   string
	config patroniConfig
	err    error
}

func isPatroni(hp hostProcess) bool {
	if name, err := hp.proc.Name(); err == nil && name == "patroni" {
		return true
	}
	for i := 0; i < len(hp.cmdline) && i < 2; i++ {
		if filepath.Base(hp.cmdline[i]) == "patroni" {
			return true
		}
	}
	return false
}

func collectPatroni(dir *samples.Dir, procs []hostProcess, srv ServerInfo, pm postmasterInfo) {
	var found, unknown []patroniProcess
	for _, hp := range patroniParents(procs) {
		p := newPatroniProcess(hp)
		switch p.manages(srv, pm) {
		case yes:
			found = append(found, p)
		case cannot:
			unknown = append(unknown, p)
		default:
			log.Infof("Patroni process %d does not manage the server on port %d", p.pid, srv.Port)
		}
	}
	if len(found) == 0 {
		found = unknown
	}
	if len(found) == 0 {
		return
	}
	var body []byte
	err := fmt.Errorf("%d Patroni processes, cannot tell which one manages the server", len(found))
	if len(found) == 1 {
		body, err = queryPatroni(found[0])
	}
	if err != nil {
		log.Infof("Cannot query Patroni: %s", err)
		body = []byte("error: " + err.Error() + "\n")
	}
	if err := dir.WriteRaw("patroni", []byte(samples.MaskSecrets(string(body)))); err != nil {
		log.Warnf("%s", err)
	}
}

func patroniParents(procs []hostProcess) []hostProcess {
	pids := map[int32]bool{}
	for _, hp := range procs {
		pids[hp.proc.Pid] = true
	}
	var out []hostProcess
	for _, hp := range procs {
		if !pids[hp.ppid] {
			out = append(out, hp)
		}
	}
	return out
}

func newPatroniProcess(hp hostProcess) patroniProcess {
	p := patroniProcess{pid: int(hp.proc.Pid), root: hostRoot(int(hp.proc.Pid))}
	p.config, p.err = readPatroniConfig(hp)
	return p
}

func (p patroniProcess) manages(srv ServerInfo, pm postmasterInfo) check {
	compared := cannot
	dataDir := srv.DataDir
	if dataDir == "" {
		dataDir = pm.dataDir
	}
	if d := p.config.PostgreSQL.DataDir; filepath.IsAbs(d) && dataDir != "" {
		if !samePath(d, dataDir) {
			return no
		}
		compared = yes
	}
	listen := p.config.PostgreSQL.Listen
	port, err := strconv.Atoi(listen[strings.LastIndex(listen, ":")+1:])
	if err == nil && srv.Port != 0 {
		if port != srv.Port {
			return no
		}
		compared = yes
	}
	if pm.pid == 0 {
		return compared
	}
	own, errOwn := os.Stat(p.root)
	server, errServer := os.Stat(hostRoot(pm.pid))
	if errOwn == nil && errServer == nil && !os.SameFile(own, server) {
		return no
	}
	return compared
}

func readPatroniConfig(hp hostProcess) (patroniConfig, error) {
	var cfg patroniConfig
	env, err := hp.proc.Environ()
	if err != nil {
		return cfg, fmt.Errorf("cannot read the Patroni configuration: %w", err)
	}
	vars := map[string]string{}
	for _, kv := range env {
		name, v, _ := strings.Cut(kv, "=")
		vars[name] = v
	}
	if path := patroniConfigPath(hp); path != "" {
		files, err := patroniConfigFiles(path)
		if err != nil {
			return cfg, fmt.Errorf("cannot read the Patroni configuration: %w", err)
		}
		for _, b := range files {
			if err := yaml.Unmarshal(b, &cfg); err != nil {
				return cfg, errors.New("cannot parse the Patroni configuration")
			}
		}
	} else if v := vars["PATRONI_CONFIGURATION"]; v != "" {
		if err := yaml.Unmarshal([]byte(v), &cfg); err != nil {
			return cfg, errors.New("cannot parse the Patroni configuration")
		}
		return cfg, nil
	}
	for name, field := range map[string]*string{
		"PATRONI_RESTAPI_CERTFILE":    &cfg.RestAPI.CertFile,
		"PATRONI_RESTAPI_LISTEN":      &cfg.RestAPI.Listen,
		"PATRONI_POSTGRESQL_LISTEN":   &cfg.PostgreSQL.Listen,
		"PATRONI_POSTGRESQL_DATA_DIR": &cfg.PostgreSQL.DataDir,
	} {
		if v := vars[name]; v != "" {
			*field = v
		}
	}
	return cfg, nil
}

func patroniConfigFiles(path string) ([][]byte, error) {
	paths := []string{path}
	if fi, err := os.Stat(path); err == nil && fi.IsDir() {
		entries, err := os.ReadDir(path)
		if err != nil {
			return nil, err
		}
		paths = nil
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".yml") || strings.HasSuffix(e.Name(), ".yaml") {
				paths = append(paths, filepath.Join(path, e.Name()))
			}
		}
	}
	var files [][]byte
	for _, p := range paths {
		b, err := readRegular(p)
		if err != nil {
			return nil, err
		}
		files = append(files, b)
	}
	return files, nil
}

func queryPatroni(p patroniProcess) ([]byte, error) {
	if p.err != nil {
		return nil, p.err
	}
	host, port := patroniAddress(p.config.RestAPI.Listen)
	scheme := "http"
	transport := &http.Transport{Proxy: nil}
	if p.config.RestAPI.CertFile != "" {
		scheme = "https"
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Timeout:   3 * time.Second,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Get(scheme + "://" + net.JoinHostPort(host, port) + "/cluster")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, patroniMaxBody))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET /cluster returned %s", resp.Status)
	}
	return body, nil
}

func patroniConfigPath(hp hostProcess) string {
	script := slices.IndexFunc(hp.cmdline, func(arg string) bool { return filepath.Base(arg) == "patroni" })
	for _, arg := range hp.cmdline[script+1:] {
		switch {
		case script < 0, strings.HasPrefix(arg, "-"):
		case filepath.IsAbs(arg):
			return filepath.Join(hostRoot(int(hp.proc.Pid)), arg)
		default:
			return filepath.Join("/proc", strconv.Itoa(int(hp.proc.Pid)), "cwd", arg)
		}
	}
	return ""
}

func patroniAddress(listen string) (string, string) {
	host, port := listen, "8008"
	if i := strings.LastIndex(listen, ":"); i >= 0 {
		host = listen[:i]
		if listen[i+1:] != "" {
			port = listen[i+1:]
		}
	} else if _, err := strconv.Atoi(listen); err == nil {
		host, port = "", listen
	}
	host = strings.Trim(host, "[]")
	if ip := net.ParseIP(host); host == "" || host == "*" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return host, port
}
