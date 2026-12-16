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

// Package logparser reads the slow queries written by mongod/mongos to the diagnostic log
// and converts them to proto.SystemProfile documents, so they can be processed the same
// way as documents read from the system.profile collection.
//
// Both the structured JSON log format (MongoDB 4.4+) and the plain text format used by
// MongoDB 4.2 and earlier are supported. The format is detected line by line.
package logparser

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/percona/percona-toolkit/src/go/mongolib/proto"
)

// MaxLineSize is the maximum size of a single log line
var MaxLineSize = 64 * 1024 * 1024

// Options are used to filter the log entries
type Options struct {
	// If not zero, entries before Since or after Until are skipped
	Since time.Time
	Until time.Time
	// OnError reports oversized lines and slow queries that cannot be parsed.
	OnError func(lineNumber int, err error)
}

// Counters has information about the parsed lines
type Counters struct {
	Lines       int // total number of lines read
	SlowQueries int // lines identified as slow query entries
	Parsed      int // slow query entries returned to the caller
	Unparsable  int // oversized lines and slow query entries that could not be parsed
	OutOfRange  int // slow query entries skipped because of the Since/Until options
	Ignored     int // slow query entries with no query shape (internal operations, write batches whose statements were logged)
}

type connInfo struct {
	remote string
	user   string
}

// Parser parses MongoDB log files. The same parser should be used for all the log files
// of a server (in chronological order) so connection information (client address and
// authenticated user) can be tracked across rotated files.
type Parser struct {
	opts       Options
	conns      map[string]*connInfo
	counters   Counters
	statements map[string]writeStatement
	lineNum    int // line number in the current reader
}

// New returns a new log parser
func New(opts Options) *Parser {
	return &Parser{
		opts:       opts,
		conns:      make(map[string]*connInfo),
		statements: make(map[string]writeStatement),
	}
}

// Counters returns information about the lines processed so far
func (p *Parser) Counters() Counters {
	return p.counters
}

// Parse reads the log from r and calls fn for every slow query found. Parsing stops if fn
// returns an error.
func (p *Parser) Parse(r io.Reader, fn func(proto.SystemProfile) error) error {
	p.lineNum = 0
	reader := bufio.NewReaderSize(r, 1024*1024)
	for {
		line, err := reader.ReadSlice('\n')
		// Drain oversized records without retaining the rest of the line.
		if err == bufio.ErrBufferFull {
			line = bytes.Clone(line)
			for err == bufio.ErrBufferFull {
				var part []byte
				part, err = reader.ReadSlice('\n')
				if len(line) <= MaxLineSize+1 {
					line = append(line, part...)
				}
			}
		}
		if err == io.EOF && len(line) == 0 {
			return nil
		}
		if err != nil && err != io.EOF {
			return err
		}
		doc, ok := p.ParseLine(bytes.TrimRight(line, "\r\n"))
		if !ok {
			continue
		}
		if err := fn(doc); err != nil {
			return err
		}
	}
}

// ParseLine parses a single log line. It returns true if the line is a slow query entry
// that must be processed. Lines with connection information are used to keep track
// of the client address and authenticated user of each connection.
func (p *Parser) ParseLine(line []byte) (proto.SystemProfile, bool) {
	p.counters.Lines++
	p.lineNum++
	if len(line) > MaxLineSize {
		head := bytes.TrimSpace(line[:min(len(line), 256)])
		if bytes.HasPrefix(head, []byte("{")) {
			if m := reJSONCtx.FindSubmatch(head); m != nil {
				delete(p.statements, string(m[1]))
			}
		} else if m := reLegacyLine.FindSubmatch(head); m != nil {
			delete(p.statements, string(m[2]))
		}
		p.unparsable(fmt.Errorf("log line exceeds %d bytes", MaxLineSize))
		return proto.SystemProfile{}, false
	}

	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return proto.SystemProfile{}, false
	}

	var (
		entry *slowQuery
		err   error
	)
	if line[0] == '{' {
		entry, err = p.parseJSONLine(line)
	} else {
		entry, err = p.parseLegacyLine(string(line))
	}

	if entry == nil {
		return proto.SystemProfile{}, false
	}
	p.counters.SlowQueries++

	if err != nil {
		// Any other operation on the connection ends the current write batch
		delete(p.statements, entry.ctx)
		p.unparsable(err)
		return proto.SystemProfile{}, false
	}
	// isLoggedWriteBatch must run for every entry (ignored ones included) so the pending
	// statements of a connection are cleared by the next operation.
	if loggedBatch := p.isLoggedWriteBatch(entry); entry.ignore || loggedBatch {
		p.counters.Ignored++
		return proto.SystemProfile{}, false
	}
	if (!p.opts.Since.IsZero() && entry.doc.Ts.Before(p.opts.Since)) ||
		(!p.opts.Until.IsZero() && entry.doc.Ts.After(p.opts.Until)) {
		p.counters.OutOfRange++
		return proto.SystemProfile{}, false
	}

	if conn, ok := p.conns[entry.ctx]; ok {
		if entry.doc.Client == "" {
			entry.doc.Client = conn.remote
		}
		if entry.doc.User == "" {
			entry.doc.User = conn.user
		}
	}
	entry.doc.Client = stripPort(entry.doc.Client)

	p.counters.Parsed++
	return entry.doc, true
}

func (p *Parser) unparsable(err error) {
	p.counters.Unparsable++
	if p.opts.OnError != nil {
		p.opts.OnError(p.lineNum, err)
	}
}

// slowQuery is a slow query log entry
type slowQuery struct {
	ctx    string // connection, e.g. conn12
	doc    proto.SystemProfile
	ignore bool
}

func (p *Parser) connAccepted(ctx, remote string) {
	delete(p.statements, ctx)
	p.conns[ctx] = &connInfo{remote: remote}
}

func (p *Parser) connEnded(ctx string) {
	delete(p.conns, ctx)
	delete(p.statements, ctx)
}

type writeStatement struct {
	command string
	ns      string
	ts      time.Time
}

// Sampling can omit the enclosing command, so adjacency alone isn't enough.
func (p *Parser) isLoggedWriteBatch(entry *slowQuery) bool {
	last, pending := p.statements[entry.ctx]
	delete(p.statements, entry.ctx)
	doc := &entry.doc
	if entry.ctx == "" || entry.ignore {
		return false
	}
	switch doc.Op {
	case "update":
		p.statements[entry.ctx] = writeStatement{"update", doc.Ns, doc.Ts}
	case "remove":
		p.statements[entry.ctx] = writeStatement{"delete", doc.Ns, doc.Ts}
	case "msg":
		switch doc.Command[0].Key {
		case "update", "delete", "insert":
			p.statements[entry.ctx] = writeStatement{"bulkWrite", doc.Ns, doc.Ts}
		}
	case "command":
		if !pending || len(doc.Command) == 0 || last.command != doc.Command[0].Key {
			return false
		}
		elapsed := doc.Ts.Sub(last.ts)
		// MongoDB rounds down durations, so a 0ms write can cross a millisecond boundary.
		if elapsed < 0 || elapsed.Milliseconds() > int64(doc.Millis)+1 {
			return false
		}
		if last.command == "bulkWrite" {
			// Drivers may send nsInfo as a separate document sequence omitted from the log.
			info, ok := doc.Command.Map()["nsInfo"].(bson.A)
			if !ok {
				return true
			}
			for _, item := range info {
				if ns, ok := item.(bson.D); ok && ns.Map()["ns"] == last.ns {
					return true
				}
			}
			return false
		}
		db, _, _ := strings.Cut(doc.Ns, ".")
		coll, ok := doc.Command[0].Value.(string)
		return ok && last.ns == db+"."+coll
	}
	return false
}

func (p *Parser) connRemote(ctx, remote string) {
	if remote == "" {
		return
	}
	if conn, ok := p.conns[ctx]; ok {
		conn.remote = remote
		return
	}
	p.conns[ctx] = &connInfo{remote: remote}
}

func (p *Parser) connAuthenticated(ctx, user, db string) {
	if user == "" {
		return
	}
	if db != "" {
		user += "@" + db
	}
	if conn, ok := p.conns[ctx]; ok {
		conn.user = user
		return
	}
	p.conns[ctx] = &connInfo{user: user}
}

// normalizeOp returns the operation name used by the profiler (system.profile "op" field),
// so queries read from the logs are grouped and fingerprinted like profiler documents.
func normalizeOp(logType string, command bson.D) string {
	op := strings.ToLower(logType)
	if op != "command" || len(command) == 0 {
		return op
	}
	switch command[0].Key {
	case "find":
		return "query"
	case "getMore":
		return "getmore"
	case "insert":
		return "insert"
	case "killCursors":
		return "killcursors"
	}
	return op
}

var errTruncated = errors.New("the log line was truncated (maxLogSizeKB)")

func stripPort(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}

func connCtx(id int64) string {
	return fmt.Sprintf("conn%d", id)
}
