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
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	log "github.com/sirupsen/logrus"
	"gopkg.in/yaml.v2"

	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/samples"
)

const patroniMaxBody = 4 << 20

type patroniConfig struct {
	RestAPI struct {
		Listen   string `yaml:"listen"`
		CertFile string `yaml:"certfile"`
	} `yaml:"restapi"`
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

func collectPatroni(dir *samples.Dir, procs []hostProcess) {
	if len(procs) == 0 {
		return
	}
	body, err := queryPatroni(procs[0])
	if err != nil {
		log.Infof("Cannot query Patroni: %s", err)
		body = []byte("error: " + err.Error() + "\n")
	}
	if err := dir.WriteRaw("patroni", []byte(samples.MaskSecrets(string(body)))); err != nil {
		log.Warnf("%s", err)
	}
}

func queryPatroni(hp hostProcess) ([]byte, error) {
	procDir := filepath.Join("/proc", strconv.Itoa(int(hp.proc.Pid)))
	var cfg patroniConfig
	path := patroniConfigPath(hp.cmdline)
	if path == "" {
		log.Infof("No Patroni configuration file in the command line of process %d", hp.proc.Pid)
	} else {
		file := filepath.Join(procDir, "root", path)
		if !filepath.IsAbs(path) {
			file = filepath.Join(procDir, "cwd", path)
		}
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("cannot read the Patroni configuration: %w", err)
		}
		if err := yaml.Unmarshal(b, &cfg); err != nil {
			return nil, fmt.Errorf("cannot parse the Patroni configuration: %w", err)
		}
	}
	listen := cfg.RestAPI.Listen
	if env, err := hp.proc.Environ(); err == nil {
		for _, kv := range env {
			if v, ok := strings.CutPrefix(kv, "PATRONI_RESTAPI_LISTEN="); ok && v != "" {
				listen = v
			}
		}
	}

	host, port := patroniAddress(listen)
	scheme := "http"
	transport := &http.Transport{Proxy: nil}
	if cfg.RestAPI.CertFile != "" {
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

func patroniConfigPath(cmdline []string) string {
	for i := len(cmdline) - 1; i > 0; i-- {
		if strings.HasSuffix(cmdline[i], ".yml") || strings.HasSuffix(cmdline[i], ".yaml") {
			return cmdline[i]
		}
	}
	return ""
}

func patroniAddress(listen string) (string, string) {
	host, port := "", "8008"
	if listen != "" {
		if h, p, err := net.SplitHostPort(listen); err == nil {
			host = h
			if p != "" {
				port = p
			}
		} else if _, err := strconv.Atoi(listen); err == nil {
			port = listen
		} else {
			host = strings.Trim(listen, "[]")
		}
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return host, port
}
