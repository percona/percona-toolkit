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

package collect

import (
	"bytes"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unicode"

	log "github.com/sirupsen/logrus"

	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/samples"
)

const (
	configMaxDepth = 10
	configMaxLinks = 40
	configMaxBytes = 1 << 20
)

var (
	errTooLarge     = errors.New("file larger than 1 MiB")
	errMissing      = errors.New("no such file or directory")
	errNotRegular   = errors.New("not a regular file")
	errAbsoluteLink = errors.New("absolute symbolic link in a container")
	errTooManyLinks = errors.New("too many levels of symbolic links")
)

type includeKind int

const (
	includeFile includeKind = iota
	includeIfExists
	includeDir
)

var includeKinds = map[string]includeKind{
	"include":           includeFile,
	"include_if_exists": includeIfExists,
	"include_dir":       includeDir,
}

type configReader struct {
	db        *sql.DB
	root      string
	contained bool
	seen      map[string]bool
	out       bytes.Buffer
	read      int
	first     string
}

func collectConfig(db *sql.DB, dir *samples.Dir, settings *samples.Rows, local bool, pm postmasterInfo) {
	cr := &configReader{db: db, seen: map[string]bool{}}
	if local {
		cr.root = hostRoot(pm.pid)
		cr.contained = cr.root != "" && !sameFile(cr.root, "/")
	} else {
		pm = postmasterInfo{}
	}
	configFile, ok := setting(settings, "config_file")
	if !ok {
		configFile = pm.configFile
	}
	if configFile == "" && pm.dataDir != "" {
		configFile = path.Join(pm.dataDir, "postgresql.conf")
	}
	dataDir, ok := setting(settings, "data_directory")
	if !ok {
		dataDir = pm.dataDir
	}

	if configFile == "" {
		cr.first = samples.ConfigHidden
		if settings != nil && settings.Error != "" {
			cr.first = settings.Error
		}
	} else {
		cr.file(configFile, includeFile, 0)
	}
	if dataDir != "" {
		cr.file(path.Join(dataDir, "postgresql.auto.conf"), includeIfExists, 0)
	}

	b := cr.out.Bytes()
	if cr.read == 0 {
		log.Infof("Cannot read the configuration files: %s", cr.first)
		b = []byte("error: " + cr.first + "\n")
	}
	if err := dir.WriteRaw("config-files", b); err != nil {
		log.Warnf("%s", err)
	}
}

func (cr *configReader) enter(p string, depth int) (string, bool) {
	p = path.Clean(p)
	if cr.seen[p] {
		return p, false
	}
	cr.seen[p] = true
	if depth > configMaxDepth {
		cr.fail(p, "maximum nesting depth exceeded")
		return p, false
	}
	return p, true
}

func (cr *configReader) file(p string, kind includeKind, depth int) {
	p, ok := cr.enter(p, depth)
	if !ok {
		return
	}
	content, found, err := cr.readFile(p, kind == includeIfExists)
	if err != nil {
		cr.fail(p, err.Error())
		return
	}
	if !found {
		return
	}
	cr.add(p, content)
	for _, line := range strings.Split(content, "\n") {
		incKind, target, isInclude := parseInclude(line)
		if !isInclude {
			continue
		}
		if !path.IsAbs(target) {
			target = path.Join(path.Dir(p), target)
		}
		if incKind == includeDir {
			cr.dir(target, depth+1)
		} else {
			cr.file(target, incKind, depth+1)
		}
	}
}

func (cr *configReader) dir(p string, depth int) {
	p, ok := cr.enter(p, depth)
	if !ok {
		return
	}
	names, err := cr.listDir(p)
	if err != nil {
		cr.fail(p, err.Error())
		return
	}
	sort.Strings(names)
	for _, name := range names {
		if strings.HasSuffix(name, ".conf") && !strings.HasPrefix(name, ".") {
			cr.file(path.Join(p, name), includeFile, depth)
		}
	}
}

func (cr *configReader) add(p, content string) {
	log.Debugf("Collected %s", p)
	cr.out.WriteString(samples.ConfigHeader(p, ""))
	if content != "" {
		for _, line := range strings.Split(strings.TrimSuffix(content, "\n"), "\n") {
			cr.out.WriteString(samples.MaskConfigLine(line) + "\n")
		}
	}
	cr.read++
}

func (cr *configReader) fail(p, msg string) {
	msg, _, _ = strings.Cut(msg, "\n")
	log.Infof("Cannot read %s: %s", p, msg)
	if cr.first == "" {
		cr.first = msg
	}
	cr.out.WriteString(samples.ConfigHeader(p, msg))
}

func (cr *configReader) readFile(p string, missingOK bool) (string, bool, error) {
	var hostErr error
	if cr.root != "" {
		b, err := cr.readHostFile(p)
		switch {
		case err == nil:
			return string(b), true, nil
		case errors.Is(err, errTooLarge), errors.Is(err, errNotRegular):
			return "", false, err
		case missingOK && errors.Is(err, fs.ErrNotExist):
			return "", false, nil
		case errors.Is(err, fs.ErrNotExist):
			return "", false, errMissing
		}
		hostErr = pathError(err)
		log.Debugf("Cannot read %s on the host: %s", p, err)
	}
	content, found, err := cr.sqlReadFile(p, missingOK)
	switch {
	case errors.Is(err, errTooLarge), errors.Is(err, errNotRegular):
		return "", false, err
	case err != nil:
		return "", false, bothFailed(hostErr, err)
	}
	return content, found, nil
}

func (cr *configReader) sqlReadFile(p string, missingOK bool) (string, bool, error) {
	var content string
	var found bool
	err := readOnly(cr.db, func(tx *sql.Tx) error {
		var err error
		content, found, err = txReadFile(tx, p, missingOK)
		return err
	})
	if err != nil {
		return "", false, err
	}
	return content, found, nil
}

func txReadFile(tx *sql.Tx, p string, missingOK bool) (string, bool, error) {
	var size sql.NullInt64
	var isDir sql.NullBool
	if err := tx.QueryRow("SELECT size, isdir FROM pg_stat_file($1::text, true)", p).Scan(&size, &isDir); err != nil {
		return "", false, err
	}
	switch {
	case !isDir.Valid && missingOK:
		return "", false, nil
	case !isDir.Valid:
		return "", false, errMissing
	case isDir.Bool:
		return "", false, errNotRegular
	case size.Int64 == 0:
		return "", true, nil
	case size.Int64 > configMaxBytes:
		return "", false, errTooLarge
	}
	var content sql.NullString
	var err error
	if missingOK {
		err = tx.QueryRow("SELECT pg_read_file($1::text, 0, $2::bigint, true)", p, configMaxBytes+1).Scan(&content)
	} else {
		err = tx.QueryRow("SELECT pg_read_file($1::text, 0, $2::bigint)", p, configMaxBytes+1).Scan(&content)
	}
	if err != nil {
		return "", false, err
	}
	if len(content.String) > configMaxBytes {
		return "", false, errTooLarge
	}
	return content.String, content.Valid, nil
}

func (cr *configReader) readHostFile(p string) ([]byte, error) {
	hp, err := cr.hostPath(p)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(hp, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errNotRegular
	}
	b, err := io.ReadAll(io.LimitReader(f, configMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > configMaxBytes {
		return nil, errTooLarge
	}
	return b, nil
}

func (cr *configReader) hostPath(p string) (string, error) {
	if !cr.contained {
		return filepath.Join(cr.root, p), nil
	}
	resolved := "/"
	rest := strings.Split(p, "/")
	links := 0
	for len(rest) > 0 {
		name := rest[0]
		rest = rest[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			resolved = path.Dir(resolved)
			continue
		}
		next := path.Join(resolved, name)
		fi, err := os.Lstat(filepath.Join(cr.root, next))
		if err != nil {
			return "", err
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			resolved = next
			continue
		}
		if links++; links > configMaxLinks {
			return "", errTooManyLinks
		}
		target, err := os.Readlink(filepath.Join(cr.root, next))
		if err != nil {
			return "", err
		}
		if path.IsAbs(target) {
			return "", errAbsoluteLink
		}
		rest = append(strings.Split(target, "/"), rest...)
	}
	return filepath.Join(cr.root, resolved), nil
}

func (cr *configReader) listDir(p string) ([]string, error) {
	var hostErr error
	if cr.root != "" {
		names, err := cr.listHostDir(p)
		switch {
		case err == nil:
			return names, nil
		case errors.Is(err, fs.ErrNotExist):
			return nil, errMissing
		}
		hostErr = pathError(err)
		log.Debugf("Cannot list %s on the host: %s", p, err)
	}
	names, err := cr.sqlListDir(p)
	if err != nil {
		return nil, bothFailed(hostErr, err)
	}
	return names, nil
}

func (cr *configReader) listHostDir(p string) ([]string, error) {
	hp, err := cr.hostPath(p)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(hp)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if ep, err := cr.hostPath(path.Join(p, e.Name())); err == nil {
			if fi, err := os.Stat(ep); err == nil && !fi.Mode().IsRegular() {
				continue
			}
		}
		names = append(names, e.Name())
	}
	return names, nil
}

func (cr *configReader) sqlListDir(p string) ([]string, error) {
	var names []string
	err := readOnly(cr.db, func(tx *sql.Tx) error {
		var err error
		names, err = txListDir(tx, p)
		return err
	})
	return names, err
}

func txListDir(tx *sql.Tx, p string) ([]string, error) {
	rows, err := tx.Query(`SELECT name
  FROM pg_ls_dir($1::text) AS name
 WHERE NOT coalesce((pg_stat_file($1::text || '/' || name, true)).isdir, false)`, p)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func bothFailed(hostErr, sqlErr error) error {
	if hostErr == nil {
		return sqlErr
	}
	return errors.New(hostErr.Error() + "; " + sqlErr.Error())
}

func pathError(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

func parseInclude(line string) (includeKind, string, bool) {
	line = strings.TrimSpace(samples.StripConfigComment(line))
	end := strings.IndexFunc(line, func(r rune) bool { return r == '=' || r == '\'' || unicode.IsSpace(r) })
	if end < 0 {
		return 0, "", false
	}
	kind, ok := includeKinds[strings.ToLower(line[:end])]
	if !ok {
		return 0, "", false
	}
	value := configValue(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line[end:]), "=")))
	return kind, value, value != ""
}

func configValue(s string) string {
	if !strings.HasPrefix(s, "'") {
		if end := strings.IndexFunc(s, unicode.IsSpace); end >= 0 {
			s = s[:end]
		}
		return s
	}
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' && i+1 < len(s):
			i++
			b.WriteByte(s[i])
		case c == '\'' && i+1 < len(s) && s[i+1] == '\'':
			i++
			b.WriteByte('\'')
		case c == '\'':
			return b.String()
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}
