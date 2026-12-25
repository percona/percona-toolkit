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
	"slices"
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
	Hostname  string
	IP        string
	HostPort  string
	RSName    string
	Version   string
	State     string
	LogFile   string
	Stopped   bool            // the log ends with a process stop
	named     bool            // the log gives the host name
	peers     map[string]bool // host:port of other members named in the log
	firstSeen time.Time
	lastSeen  time.Time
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
		var firstTS, lastTS time.Time
		peers := map[string]bool{}

		if err := collect.ForEachLine(path, CLI.GrepCmd, false, func(line string) error {
			// Every line counts here, because a quiet log can have no events at all.
			if ts, _, ok := regex.SearchDateFromLog(line); ok {
				lastTS = ts
				if firstTS.IsZero() {
					firstTS = ts
				}
			}
			if m := peerHost.FindStringSubmatch(line); m != nil && !strings.Contains(line, `"Found self in config"`) {
				peers[strings.ToLower(m[1]+m[2])] = true
			}
			ev := parser.ParseLine(path, line, ctx)
			if ev == nil {
				return nil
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

		flushTS := lastTS
		if flushTS.IsZero() {
			flushTS = time.Now()
		}
		ctx.FlushToTranslateDB(flushTS)

		// Fall back: if structured parser didn't catch state, try regex pipeline.
		if lastState == "" && isRegularFile(path) {
			lastState = s.stateFromRegex(path)
		}

		hp := ctx.HostPort()
		files = append(files, nodeSummary{
			Hostname:  hostname,
			IP:        ctx.ServerIP,
			HostPort:  hp,
			RSName:    ctx.RSName,
			Version:   ctx.Version,
			State:     lastState,
			LogFile:   path,
			Stopped:   stopped,
			peers:     peers,
			firstSeen: firstTS,
			lastSeen:  lastTS,
			named:     ctx.ServerHost != "",
		})
	}
	return mergeFiles(files), nil
}

// peerHost finds the other server in a heartbeat, member state, sync source or connection
// line. A shard sometimes connects to itself. Its files then stay separate, which is better
// than hiding another node.
var peerHost = regexp.MustCompile(`"(?:hostAndPort|target|syncSource|oldSyncSource|newSyncSource|senderHost)":"([^":]+:[0-9]+)"` +
	`|(?i:\bMember |heartbeat[^"]* to |sync source[^"{]*? |\bconnecting to |\bconnection to )([^\s",:]+:[0-9]+)`)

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

// mergeFiles joins the log files of one node. A rotated log can lack the host:port. Such a
// file joins another one with the same full host name, or, when it has no host name, one
// that it is a rotated part of. When no node or several nodes fit, it stays separate.
func mergeFiles(files []nodeSummary) []nodeSummary {
	var groups [][]nodeSummary
	for _, f := range files {
		if !strings.Contains(f.HostPort, ":") {
			continue
		}
		at := slices.IndexFunc(groups, func(group []nodeSummary) bool {
			return group[0].HostPort == f.HostPort && f.sameReplicaSet(group)
		})
		if at < 0 {
			at = len(groups)
			groups = append(groups, nil)
		}
		groups[at] = append(groups[at], f)
	}
	for _, f := range files {
		if strings.Contains(f.HostPort, ":") {
			continue
		}
		fits := -1
		count := 0
		for i, group := range groups {
			if f.belongsTo(group) {
				fits = i
				count++
			}
		}
		if count == 1 {
			if !f.named {
				logger.Warn().Str("path", utils.StripControls(f.LogFile)).Str("node", groups[fits][0].Hostname).
					Msg("no host name in this log, joined with the node by its file name only")
			}
			groups[fits] = append(groups[fits], f)
		} else {
			groups = append(groups, []nodeSummary{f})
		}
	}

	nodes := make([]nodeSummary, 0, len(groups))
	for _, group := range groups {
		// Oldest first, so that the newest value of every field wins.
		sort.SliceStable(group, func(i, j int) bool { return group[i].lastSeen.Before(group[j].lastSeen) })
		node := group[0]
		for _, f := range group[1:] {
			node.merge(f)
		}
		nodes = append(nodes, node)
	}
	return nodes
}

// belongsTo reports whether a file without host:port is from the same node as the group.
// Equal names are not enough: logs of different nodes are often copied into one folder.
// One node writes its files one after the other, and never names itself as a peer.
func (n nodeSummary) belongsTo(group []nodeSummary) bool {
	if !n.sameReplicaSet(group) {
		return false
	}
	related := false
	for _, o := range group {
		if n.firstSeen.Before(o.lastSeen) && o.firstSeen.Before(n.lastSeen) {
			return false
		}
		for peer := range n.peers {
			if sameHostPort(peer, o.HostPort) {
				return false
			}
		}
		if n.named {
			host, _, _ := strings.Cut(o.HostPort, ":")
			related = related || (o.named && strings.EqualFold(host, n.HostPort))
		} else {
			related = related || logFamily(o.LogFile) == logFamily(n.LogFile)
		}
	}
	return related
}

// sameReplicaSet reports whether no file of the group names another replica set. Pods and
// containers in different sets can have the same host name.
func (n nodeSummary) sameReplicaSet(group []nodeSummary) bool {
	for _, o := range group {
		if n.RSName != "" && o.RSName != "" && n.RSName != o.RSName {
			return false
		}
	}
	return true
}

// sameHostPort compares two host:port values. One of them can lack the domain.
func sameHostPort(a, b string) bool {
	hostA, portA, _ := strings.Cut(strings.ToLower(a), ":")
	hostB, portB, _ := strings.Cut(strings.ToLower(b), ":")
	if portA != portB {
		return false
	}
	return hostA == hostB || strings.HasPrefix(hostA, hostB+".") || strings.HasPrefix(hostB, hostA+".")
}

// merge adds another log file of the same node. The newer file wins, and the older
// one only fills what the newer one does not say.
func (n *nodeSummary) merge(o nodeSummary) {
	newer, older := *n, o
	if !o.lastSeen.Before(n.lastSeen) {
		newer, older = o, *n
	}
	if older.firstSeen.Before(newer.firstSeen) {
		newer.firstSeen = older.firstSeen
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
