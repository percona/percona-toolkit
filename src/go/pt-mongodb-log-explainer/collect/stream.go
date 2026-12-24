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
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/pkg/errors"
)

// CheckGrepCmd rejects a --grep-cmd value that is not grep or ggrep.
func CheckGrepCmd(grepCmd string) error {
	base := filepath.Base(grepCmd)
	if base != "grep" && base != "ggrep" {
		return errors.Errorf("--grep-cmd must be grep or ggrep, got %q", grepCmd)
	}
	return nil
}

// CheckLogFile requires path to resolve to a regular file or a pipe.
// Pipes are allowed so compressed logs can be read with <(zcat mongod.log.gz).
// Symlinks are followed, but devices, sockets, and directories are rejected.
func CheckLogFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return errors.Errorf("%s is a directory", path)
	}
	if !info.Mode().IsRegular() && info.Mode()&os.ModeNamedPipe == 0 {
		return errors.Errorf("%s is not a regular file or a pipe", path)
	}
	return nil
}

// GrepPath rewrites a relative path that starts with '-' so grep treats it as a file.
func GrepPath(path string) string {
	if path != "" && path[0] == '-' {
		return "./" + path
	}
	return path
}

// CheckGrep reports whether grepCmd supports PCRE (-P).
func CheckGrep(grepCmd string) error {
	cmd := exec.Command(grepCmd, "-P", "x", os.DevNull)
	err := cmd.Run()
	if err == nil {
		return nil
	}
	if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
		return nil
	}
	return errors.Errorf("%s does not support grep -P. Install GNU grep, or on macOS run: brew install grep", grepCmd)
}

// ForEachLine invokes fn for each line in path. If useGrep is true, only lines matching
// GrepAlternation() are passed (via grep -P); otherwise the whole file is scanned.
func ForEachLine(path, grepCmd string, useGrep bool, fn func(string) error) error {
	if err := CheckLogFile(path); err != nil {
		return err
	}
	if useGrep {
		return forEachLineGrep(path, grepCmd, fn)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for s.Scan() {
		if err := fn(s.Text()); err != nil {
			return err
		}
	}
	return s.Err()
}

func forEachLineGrep(path, grepCmd string, fn func(string) error) error {
	pat := GrepAlternation()
	cmd := exec.Command(grepCmd, "-a", "-P", pat, "--", GrepPath(path))
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return errors.Wrapf(err, "grep start on %s", path)
	}
	s := bufio.NewScanner(out)
	s.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for s.Scan() {
		line := s.Text()
		if strings.HasPrefix(line, "\t") {
			line = line[1:]
		}
		if err := fn(line); err != nil {
			_ = cmd.Process.Kill()
			return err
		}
	}
	_ = out.Close()
	if err := cmd.Wait(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
			return nil
		}
		return errors.Wrap(err, "grep")
	}
	return s.Err()
}
