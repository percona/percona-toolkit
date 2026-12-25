// This program is copyright 2023-2026 Percona LLC and/or its affiliates.
//
// This program is free software; you can redistribute it and/or modify it under
// the terms of the GNU General Public License as published by the Free Software
// Foundation, version 2.

package main

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/collect"
	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/parser"
	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/regex"
	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/types"
	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/utils"
	"github.com/pkg/errors"
)

type summary struct {
	Paths []string `arg:"" name:"paths" help:"MongoDB log files to analyze"`
}

func (s *summary) Help() string {
	return fmt.Sprintf(`Show cluster topology summary: each node's hostname, IP, host:port,
replica set, MongoDB version, and last known member state.

Usage:
  %[1]s summary *.log
  %[1]s summary tests/logs/replicaset/*.log
`, toolname)
}

type nodeSummary struct {
	Hostname string
	IP       string
	HostPort string
	RSName   string
	Version  string
	State    string
	LogFile  string
	Stopped  bool // the log ends with a process stop
	named    bool // the log gives the host name
	lastSeen time.Time
}

func (s *summary) Run() error {
	if len(s.Paths) == 0 {
		return errors.New("at least one log path is required")
	}
	if err := rejectRegexFlags("summary"); err != nil {
		return err
	}

	nodes, err := s.collectNodes()
	if err != nil {
		return err
	}
	if len(nodes) == 0 {
		return errors.New("no node identity found in the provided logs")
	}

	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].RSName != nodes[j].RSName {
			return nodes[i].RSName < nodes[j].RSName
		}
		return nodes[i].Hostname < nodes[j].Hostname
	})

	s.printSummary(nodes)
	return nil
}

func (s *summary) collectNodes() ([]nodeSummary, error) {
	var files []nodeSummary

	labels := parser.FallbackLabels(s.Paths)
	for _, path := range s.Paths {
		ctx := &parser.ScanContext{Label: labels[path]}
		stopped := false
		lastState := ""
		var lastTS time.Time

		if err := collect.ForEachLine(path, CLI.GrepCmd, false, func(line string) error {
			ev := parser.ParseLine(path, line, ctx)
			if ev == nil {
				return nil
			}
			if !ev.Time.IsZero() {
				lastTS = ev.Time
			}
			switch {
			case ev.EventType == "PROCESS_START":
				stopped = false
			case ev.EventType == "PROCESS_SHUTDOWN", strings.Contains(ev.Details, "aborting after"):
				stopped = true
			}
			st := extractState(ev)
			if st != "" {
				lastState = st
			}
			return nil
		}); err != nil {
			return nil, err
		}

		hostname := ctx.NodeLabel()
		if hostname == "" || hostname == "unknown" {
			continue
		}
		if lastTS.IsZero() && ctx.HostPort() == "" && ctx.Version == "" {
			logger.Warn().Str("path", utils.StripControls(path)).Msg("no MongoDB log lines found, skipping the file")
			continue
		}

		if lastTS.IsZero() {
			lastTS = time.Now()
		}
		ctx.FlushToTranslateDB(lastTS)

		// Fall back: if structured parser didn't catch state, try regex pipeline.
		if lastState == "" && isRegularFile(path) {
			lastState = s.stateFromRegex(path)
		}

		hp := ctx.HostPort()
		files = append(files, nodeSummary{
			Hostname: hostname,
			IP:       ctx.ServerIP,
			HostPort: hp,
			RSName:   ctx.RSName,
			Version:  ctx.Version,
			State:    lastState,
			LogFile:  path,
			Stopped:  stopped,
			lastSeen: lastTS,
			named:    ctx.ServerHost != "",
		})
	}
	return mergeFiles(files), nil
}

// rotatedLog matches the names given by logRotate ("mongod.log.2026-12-24T10-00-00") and
// by logrotate ("mongod.log.1", "mongod.log-20261224").
var rotatedLog = regexp.MustCompile(`^(.+\.log)[.-][0-9][0-9T:.-]*$`)

func logFamily(path string) string {
	path = filepath.Clean(path)
	if m := rotatedLog.FindStringSubmatch(filepath.Base(path)); m != nil {
		return filepath.Join(filepath.Dir(path), m[1])
	}
	return path
}

// mergeFiles joins the log files of one node. A rotated log often has no startup line, so
// a file without host:port joins the only node with the same host name, or the only node
// whose log it is a rotated part of. When two nodes fit, the file stays separate.
func mergeFiles(files []nodeSummary) []nodeSummary {
	complete := func(n nodeSummary) bool { return strings.Contains(n.HostPort, ":") }
	keys := make([]string, len(files))
	for i, f := range files {
		switch {
		case f.HostPort != "":
			keys[i] = f.HostPort
		case !f.named:
			keys[i] = logFamily(f.LogFile)
		default:
			keys[i] = f.Hostname
		}
		if complete(f) {
			continue
		}
		owners := map[string]bool{}
		for _, o := range files {
			if !complete(o) || (o.RSName != "" && f.RSName != "" && o.RSName != f.RSName) {
				continue
			}
			if (f.named && o.Hostname == f.Hostname) || (!f.named && logFamily(o.LogFile) == logFamily(f.LogFile)) {
				owners[o.HostPort] = true
			}
		}
		if len(owners) == 1 {
			for owner := range owners {
				keys[i] = owner
			}
		}
	}

	seen := map[string]int{}
	var nodes []nodeSummary
	for i, f := range files {
		if at, ok := seen[keys[i]]; ok {
			nodes[at].merge(f)
			continue
		}
		seen[keys[i]] = len(nodes)
		nodes = append(nodes, f)
	}
	return nodes
}

// merge adds another log file of the same node. The newer file wins, and the older
// one only fills what the newer one does not say.
func (n *nodeSummary) merge(o nodeSummary) {
	newer, older := *n, o
	if !o.lastSeen.Before(n.lastSeen) {
		newer, older = o, *n
	}
	if !newer.named && older.named {
		newer.Hostname, newer.named = older.Hostname, true
	}
	if !strings.Contains(newer.HostPort, ":") && older.HostPort != "" {
		newer.HostPort = older.HostPort
	}
	for _, field := range []struct {
		dst *string
		src string
	}{
		{&newer.IP, older.IP}, {&newer.RSName, older.RSName},
		{&newer.Version, older.Version}, {&newer.State, older.State},
	} {
		if *field.dst == "" {
			*field.dst = field.src
		}
	}
	*n = newer
}

func extractState(ev *types.StructuredEvent) string {
	switch ev.EventType {
	case "PRIMARY_TRANSITION":
		return "PRIMARY"
	case "STEPDOWN":
		if !ev.Tentative {
			return "SECONDARY"
		}
	case "SECONDARY_TRANSITION":
		return "SECONDARY"
	case "MEMBER_STATE":
		if strings.Contains(ev.Details, "peer=") {
			return ""
		}
		if st := stateField(ev.Details, "newState="); st != "" {
			return st
		}
		if st := stateField(ev.Details, "state="); st != "" {
			return st
		}
		upper := strings.ToUpper(ev.Details)
		for _, kw := range []string{"STARTUP2", "PRIMARY", "SECONDARY", "ARBITER", "RECOVERING", "STARTUP", "ROLLBACK", "DOWN", "REMOVED"} {
			if strings.Contains(upper, kw) {
				return kw
			}
		}
	}
	return ""
}

func stateField(details, key string) string {
	i := strings.Index(details, key)
	if i < 0 {
		return ""
	}
	rest := details[i+len(key):]
	end := strings.IndexAny(rest, " \t")
	if end >= 0 {
		rest = rest[:end]
	}
	return strings.ToUpper(strings.Trim(rest, `"'`))
}

func (s *summary) stateFromRegex(path string) string {
	regexes := make(types.RegexMap, len(regex.IdentsMap)+len(regex.StatesMap))
	regexes.Merge(regex.IdentsMap)
	regexes.Merge(regex.StatesMap)
	timeline, err := timelineFromPaths([]string{path}, regexes)
	if err != nil {
		return ""
	}
	ctxs := timeline.GetLatestContextsByNodes()
	for _, logCtx := range ctxs {
		if st := logCtx.State(); st != "" {
			return st
		}
	}
	return ""
}

func (s *summary) printSummary(nodes []nodeSummary) {
	currentRS := ""

	for i, n := range nodes {
		if n.RSName != currentRS {
			if i > 0 {
				fmt.Println()
			}
			rs := n.RSName
			if rs == "" {
				rs = "(no replica set)"
			}
			fmt.Println(utils.Paint(utils.BrightWhiteText, "Replica Set: "+rs))
			fmt.Println(utils.Paint(utils.BrightWhiteText, strings.Repeat("─", 50)))
			currentRS = n.RSName
		}

		color := nodeColor(i)

		hostname := utils.Paint(color, n.Hostname)
		ip := n.IP
		if ip == "" {
			ip = "-"
		}
		hp := n.HostPort
		if hp == "" {
			hp = "-"
		}
		version := n.Version
		if version == "" {
			version = "-"
		}
		state := n.State
		if state == "" {
			state = "UNKNOWN"
		}
		stateDisplay := utils.PaintForState(state, state)
		if n.Stopped {
			stateDisplay += " (process stopped)"
		}

		fmt.Printf("  %s\n", hostname)
		fmt.Printf("    %-12s %s\n", utils.Paint(utils.BlueText, "IP:"), ip)
		fmt.Printf("    %-12s %s\n", utils.Paint(utils.BlueText, "Host:Port:"), hp)
		fmt.Printf("    %-12s %s\n", utils.Paint(utils.BlueText, "Version:"), version)
		fmt.Printf("    %-12s %s\n", utils.Paint(utils.BlueText, "State:"), stateDisplay)
	}
}

var memberColors = []utils.Color{
	utils.BrightCyanText,
	utils.BrightMagentaText,
	utils.BrightGreenText,
	utils.BrightYellowText,
	utils.BrightBlueText,
	utils.BrightWhiteText,
}

func nodeColor(idx int) utils.Color {
	return memberColors[idx%len(memberColors)]
}
