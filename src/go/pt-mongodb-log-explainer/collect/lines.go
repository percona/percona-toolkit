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
	"bytes"
	"io"
	"os"

	"github.com/rs/zerolog/log"
)

// maxLineLength is far above what MongoDB writes. Longer lines come from damaged files.
const maxLineLength = 16 * 1024 * 1024

// ScanLines calls fn for each line of r. Lines above maxLineLength are skipped with a
// warning, so one damaged line does not hide the rest of the log. NUL bytes in front
// of a line, left behind when a log is truncated while in use, are dropped.
func ScanLines(r io.Reader, path string, fn func(string) error) error {
	br := bufio.NewReaderSize(r, 64*1024)
	var line []byte
	tooLong, skipped := false, 0
	for {
		chunk, err := br.ReadSlice('\n')
		if err != nil && err != bufio.ErrBufferFull && err != io.EOF {
			return err
		}
		if len(line) == 0 {
			chunk = bytes.TrimLeft(chunk, "\x00")
		}
		if !tooLong {
			line = append(line, chunk...)
			tooLong = len(line) > maxLineLength
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if tooLong {
			skipped++
		} else if len(line) > 0 {
			if fnErr := fn(string(bytes.TrimRight(line, "\r\n"))); fnErr != nil {
				return fnErr
			}
		}
		line, tooLong = line[:0], false
		if err == io.EOF {
			break
		}
	}
	if skipped > 0 {
		log.Warn().Str("path", path).Int("lines", skipped).Msg("skipped lines longer than 16 MB")
	}
	return nil
}

// GrepEnv makes grep compare bytes. In a UTF-8 locale it does not match across
// invalid sequences, which old text logs contain.
func GrepEnv() []string {
	return append(os.Environ(), "LC_ALL=C")
}

// UniquePaths drops repeated files, which would count every event twice.
func UniquePaths(paths []string) []string {
	var seen []os.FileInfo
	var out []string
next:
	for _, p := range paths {
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
			for _, other := range seen {
				if os.SameFile(info, other) {
					log.Warn().Str("path", p).Msg("file given more than once, ignoring the repetition")
					continue next
				}
			}
			seen = append(seen, info)
		}
		out = append(out, p)
	}
	return out
}
