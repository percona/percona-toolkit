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

// Percona Toolkit configuration files. Each line is "option" or "option=value" (the long option name without the
// leading dashes); lines starting with # are comments, and the arguments after a line "--" are positional
// arguments. The files are read in order, before the command line:
//
//	/etc/percona-toolkit/percona-toolkit.conf
//	/etc/percona-toolkit/pt-unused-indexes.conf
//	$HOME/.percona-toolkit.conf
//	$HOME/.pt-unused-indexes.conf
//
// "--config FILE[,FILE...]" as the first argument reads those files instead.

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

func defaultConfigFiles() []string {
	files := []string{"/etc/percona-toolkit/percona-toolkit.conf", "/etc/percona-toolkit/" + toolName + ".conf"}
	if home, err := os.UserHomeDir(); err == nil {
		files = append(files, filepath.Join(home, ".percona-toolkit.conf"), filepath.Join(home, "."+toolName+".conf"))
	}
	return files
}

// configArgs returns the arguments from the configuration files followed by the command-line arguments.
func configArgs(args []string) ([]string, error) {
	files, explicit := defaultConfigFiles(), false
	if len(args) > 0 && (args[0] == "--config" || args[0] == "-config") {
		if len(args) < 2 {
			return nil, errors.New("option --config needs a value")
		}
		files, explicit, args = strings.Split(args[1], ","), true, args[2:]
	} else if len(args) > 0 && (strings.HasPrefix(args[0], "--config=") || strings.HasPrefix(args[0], "-config=")) {
		_, v, _ := strings.Cut(args[0], "=")
		files, explicit, args = strings.Split(v, ","), true, args[1:]
	}
	for _, a := range args {
		if a == "--config" || a == "-config" || strings.HasPrefix(a, "--config=") || strings.HasPrefix(a, "-config=") {
			return nil, errors.New("--config must be the first option on the command line")
		}
		if a == "--" {
			break
		}
	}
	var opts, positional []string
	for _, f := range files {
		o, p, err := readConfigFile(f)
		if err != nil {
			if !explicit && errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("config file %s: %w", f, err)
		}
		opts, positional = append(opts, o...), append(positional, p...)
	}
	out := append(opts, args...)
	if len(positional) > 0 {
		// Positional arguments from the files come after the command line's options and arguments.
		out = append(out, positional...)
	}
	return out, nil
}

func readConfigFile(path string) (opts, positional []string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	rest := false
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if rest {
			positional = append(positional, line)
			continue
		}
		if line == "--" {
			rest = true
			continue
		}
		name, value, hasValue := strings.Cut(line, "=")
		name = strings.TrimSpace(strings.TrimLeft(name, "-"))
		if name == "" || name == "config" {
			return nil, nil, fmt.Errorf("line %d: invalid option %q", n, line)
		}
		if hasValue {
			opts = append(opts, "--"+name+"="+strings.TrimSpace(value))
		} else {
			opts = append(opts, "--"+name)
		}
	}
	return opts, positional, sc.Err()
}
