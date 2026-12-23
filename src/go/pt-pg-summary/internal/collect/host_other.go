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

//go:build !linux

package collect

import (
	"github.com/percona/percona-toolkit/src/go/pt-pg-summary/internal/samples"
)

func collectHost(dir *samples.Dir, srv ServerInfo, opts Options) (string, postmasterInfo) {
	if opts.ViaSocket {
		return "local", postmasterInfo{}
	}
	return "unknown", postmasterInfo{}
}

func hostRoot(int) string {
	return ""
}
