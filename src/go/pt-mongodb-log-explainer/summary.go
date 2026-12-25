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
	Stopped   bool   // the log ends with a process stop
	named     bool   // the log gives the host name
	self      string // host:port of this node in the replica set config, when the log proves it
	removed   bool   // the log says that this node is not a member of the config
	ctx       *parser.ScanContext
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
	files, err := readNodeFiles(s.Paths)
	if err != nil {
		return nil, err
	}
	for i, f := range files {
		flushTS := f.lastSeen
		if flushTS.IsZero() {
			flushTS = time.Now()
		}
		f.ctx.FlushToTranslateDB(flushTS)

		// Fall back: if structured parser didn't catch state, try regex pipeline.
		if f.State == "" && isRegularFile(f.LogFile) {
			files[i].State = s.stateFromRegex(f.LogFile)
		}
	}
	return mergeFiles(files), nil
}

// readNodeFiles reads what each log says about its own node.
func readNodeFiles(paths []string) ([]nodeSummary, error) {
	var files []nodeSummary

	labels := parser.FallbackLabels(paths)
	for _, path := range paths {
		ctx := &parser.ScanContext{Label: labels[path]}
		stopped := false
		lastState := ""
		var firstTS, lastTS time.Time
		self := ""
		removed := false
		peers := map[string]bool{}

		if err := collect.ForEachLine(path, CLI.GrepCmd, false, func(line string) error {
			// Every line counts here, because a quiet log can have no events at all.
			if ts, _, ok := regex.SearchDateFromLog(line); ok {
				lastTS = ts
				if firstTS.IsZero() {
					firstTS = ts
				}
			}
			if strings.Contains(line, "Found self in config") || strings.Contains(line, "This node is ") {
				if m := selfHost.FindStringSubmatch(line); m != nil {
					self = hostPortWithBrackets(m[1] + m[2])
				}
			} else if ctx.ServerHost == "" { // the peers matter only when the log has no name
				for _, peer := range peersOf(line) {
					peers[peer] = true
				}
			}
			if strings.Contains(line, "This node is not a member of the config") {
				removed = true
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
			self:      self,
			removed:   removed,
			ctx:       ctx,
			peers:     peers,
			firstSeen: firstTS,
			lastSeen:  lastTS,
			named:     ctx.ServerHost != "",
		})
	}
	return files, nil
}

// selfHost finds the line in which a member says which entry of the config it is.
var selfHost = regexp.MustCompile(`"msg":"Found self in config".*"hostAndPort":"([^"]+:[0-9]+)"|\] This node is ([^\s"]+:[0-9]+) in the config`)

// peerHost finds other members on lines that talk about them. Config lines list every
// member, including this node, so they are not used here.
var peerHost = regexp.MustCompile(`"(?:hostAndPort|target|from|senderHost|syncTarget|syncSource|syncSourceCandidate|oldSyncSource|newSyncSource|previousSyncSource)":"([^"]+:[0-9]+)"|(?:Connecting to|Member|(?:sync source|Heartbeat)[^"]*?) ([^\s",]+:[0-9]+)`)

var peerWords = []string{"hostAndPort", `"target"`, `"from"`, "senderHost", "yncSource", "syncTarget", "sync source", "Connecting to", "Member ", "Heartbeat"}

func peersOf(line string) []string {
	if !slices.ContainsFunc(peerWords, func(word string) bool { return strings.Contains(line, word) }) {
		return nil
	}
	var peers []string
	for _, m := range peerHost.FindAllStringSubmatch(line, -1) {
		peers = append(peers, hostPortWithBrackets(m[1]+m[2]))
	}
	return peers
}

// hostPortWithBrackets adds the brackets that an IPv6 address can lack: ::1:27017.
func hostPortWithBrackets(hostPort string) string {
	at := strings.LastIndex(hostPort, ":")
	host := hostPort[:at]
	if strings.Contains(host, ":") {
		host, _ = utils.SplitHostPort(host)
	}
	return strings.ToLower(host + hostPort[at:])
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

// mergeFiles returns one entry for each node.
func mergeFiles(files []nodeSummary) []nodeSummary {
	groups := groupFiles(files)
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

// groupFiles puts the log files of one node together. A cut log can lack the host name.
// Such a file joins a node when its lines prove that it is that node, or when it is a
// rotated file of the same log name and nothing in it shows another node.
func groupFiles(files []nodeSummary) [][]nodeSummary {
	files = slices.Clone(files)
	for i := range files {
		files[i].self = files[i].findSelf()
	}
	// The result must not depend on the order of the arguments.
	sort.SliceStable(files, func(i, j int) bool {
		if !files[i].firstSeen.Equal(files[j].firstSeen) {
			return files[i].firstSeen.Before(files[j].firstSeen)
		}
		return files[i].LogFile < files[j].LogFile
	})

	var groups [][]nodeSummary
	// Logs that tell most about their node come first, the others then join them.
	for _, tells := range []func(f nodeSummary) bool{
		func(f nodeSummary) bool { return f.self != "" },
		func(f nodeSummary) bool { return f.self == "" && f.RSName != "" },
		func(f nodeSummary) bool { return f.self == "" && f.RSName == "" },
	} {
		for _, f := range files {
			if portOf(f.HostPort) != "" && tells(f) {
				groups = f.joinSameHostPort(groups)
			}
		}
	}
	groups = joinDomains(groups)
	for _, f := range files {
		if portOf(f.HostPort) != "" {
			continue
		}
		var fits []int
		for i, group := range groups {
			if f.belongsTo(group) {
				fits = append(fits, i)
			}
		}
		if len(fits) == 1 {
			groups[fits[0]] = append(groups[fits[0]], f)
			continue
		}
		if at := f.rotatedWith(groups, files); at >= 0 {
			logger.Warn().Str("path", utils.StripControls(displayPath(f.LogFile))).
				Msg("this log does not show which node it is from, so it is joined by its file name only")
			groups[at] = append(groups[at], f)
			continue
		}
		if !f.named && f.self != "" {
			host, _ := utils.SplitHostPort(f.self)
			f.Hostname, f.HostPort, f.named = utils.ShortNodeName(host), f.self, true
		} else if !f.named && slices.ContainsFunc(files, func(o nodeSummary) bool {
			return o.LogFile != f.LogFile && logFamily(o.LogFile) == logFamily(f.LogFile)
		}) {
			logger.Warn().Str("path", utils.StripControls(displayPath(f.LogFile))).
				Msg("this log does not show which node it is from, so it is not joined with the other logs")
		}
		groups = append(groups, []nodeSummary{f})
	}
	return groups
}

// joinSameHostPort adds a log to the group with the same host:port. Servers can share that
// too, for example cloned machines or pods of two namespaces.
func (n nodeSummary) joinSameHostPort(groups [][]nodeSummary) [][]nodeSummary {
	var fits, best []int
	for i, group := range groups {
		if !strings.EqualFold(group[0].HostPort, n.HostPort) || !n.sameReplicaSet(group) {
			continue
		}
		sameSelf := slices.ContainsFunc(group, func(o nodeSummary) bool { return n.self != "" && o.self == n.self })
		otherSelf := slices.ContainsFunc(group, func(o nodeSummary) bool {
			return n.self != "" && o.self != "" && !sameHostPort(o.self, n.self) && n.overlaps([]nodeSummary{o})
		})
		if otherSelf {
			continue
		}
		fits = append(fits, i)
		if sameSelf || n.self == "" && !n.overlaps(group) {
			best = append(best, i)
		}
	}
	if len(best) == 1 {
		fits = best
	}
	if len(fits) == 1 {
		if at := fits[0]; n.overlaps(groups[at]) && !n.firstSeen.Equal(groups[at][0].firstSeen) {
			logger.Warn().Str("path", utils.StripControls(displayPath(n.LogFile))).Str("node", utils.StripControls(n.HostPort)).
				Msg("another log of this node covers the same time. If they are from two servers, use --skip-merge")
		}
		groups[fits[0]] = append(groups[fits[0]], n)
		return groups
	}
	if len(fits) > 1 {
		logger.Warn().Str("path", utils.StripControls(displayPath(n.LogFile))).
			Msg("this log fits more than one node with the same host name, so it is not joined with the other logs")
	}
	return append(groups, []nodeSummary{n})
}

// joinDomains joins the logs of a node that names itself "n1" in one and "n1.example.com"
// in another. The short name must fit only one longer name.
func joinDomains(groups [][]nodeSummary) [][]nodeSummary {
	for i := 0; i < len(groups); i++ {
		short := groups[i][0].HostPort
		at, fits := -1, 0
		for j := range groups {
			if long := groups[j][0].HostPort; len(long) > len(short) && sameHostPort(short, long) {
				at = j
				fits++
			}
		}
		if fits != 1 || slices.ContainsFunc(groups[i], func(f nodeSummary) bool {
			return !f.sameReplicaSet(groups[at]) || f.overlaps(groups[at]) || f.otherDomain(groups[at])
		}) {
			continue
		}
		groups[at] = append(groups[at], groups[i]...)
		groups = slices.Delete(groups, i, i+1)
		i = -1
	}
	return groups
}

// otherDomain reports whether the config gives the node a domain that the group does not have.
func (n nodeSummary) otherDomain(group []nodeSummary) bool {
	return n.self != "" && sameHostPort(n.self, n.HostPort) && !sameHostPort(n.self, group[0].HostPort)
}

// overlaps reports whether both wrote at the same time, which one process cannot do. Lines
// around a log rotation can be slightly out of order.
func (n nodeSummary) overlaps(group []nodeSummary) bool {
	return slices.ContainsFunc(group, func(o nodeSummary) bool {
		return n.firstSeen.Add(time.Second).Before(o.lastSeen) && o.firstSeen.Add(time.Second).Before(n.lastSeen)
	})
}

// findSelf returns the host:port of the node in the replica set config. It comes from the
// node's own line, or is the only member of the config that fits the host name of the log.
func (n nodeSummary) findSelf() string {
	if n.self != "" || portOf(n.HostPort) == "" {
		return n.self
	}
	self := ""
	for _, m := range n.ctx.Members {
		if !sameHostPort(m.Host, n.HostPort) {
			continue
		}
		if self != "" {
			return ""
		}
		self = strings.ToLower(m.Host)
	}
	return self
}

// belongsTo reports whether a file without host:port is from the same node as the group.
func (n nodeSummary) belongsTo(group []nodeSummary) bool {
	if !n.sameReplicaSet(group) {
		return false
	}
	if n.self != "" {
		if n.overlaps(group) {
			return false
		}
		known := slices.ContainsFunc(group, func(o nodeSummary) bool { return o.self != "" })
		return slices.ContainsFunc(group, func(o nodeSummary) bool {
			return strings.EqualFold(o.HostPort, n.self) || o.self != "" && sameHostPort(o.self, n.self) ||
				!known && sameHostPort(o.HostPort, n.self)
		})
	}
	if !n.named {
		return false
	}
	return !n.overlaps(group) && slices.ContainsFunc(group, func(o nodeSummary) bool {
		host, _ := utils.SplitHostPort(o.HostPort)
		return strings.EqualFold(host, n.HostPort)
	})
}

// rotatedWith joins a nameless rotated log with the one node of the same log name.
// It does not join when the times overlap, or when the log names that node as a peer.
func (n nodeSummary) rotatedWith(groups [][]nodeSummary, files []nodeSummary) int {
	if n.named || n.self != "" || n.removed {
		return -1
	}
	family := logFamily(n.LogFile)
	if !slices.ContainsFunc(files, func(o nodeSummary) bool {
		return o.LogFile != n.LogFile && logFamily(o.LogFile) == family
	}) {
		return -1
	}
	at := -1
	for i, group := range groups {
		if !slices.ContainsFunc(group, func(o nodeSummary) bool { return logFamily(o.LogFile) == family }) {
			continue
		}
		if at >= 0 {
			return -1
		}
		at = i
	}
	if at < 0 || !n.sameReplicaSet(groups[at]) || n.overlaps(groups[at]) {
		return -1
	}
	for _, o := range groups[at] {
		if !o.named {
			continue
		}
		for peer := range n.peers {
			host, _ := utils.SplitHostPort(peer)
			if sameHostPort(peer, o.HostPort) || sameHostPort(peer, o.self) || sameHostPort(host, o.HostPort) {
				return -1
			}
		}
	}
	return at
}

type nodeColumn struct {
	nodeSummary
	column string
}

// nodeColumns returns the node of each log and its column in list. The column is the short
// host name. Nodes that share it get the port, the domain or the replica set as well.
func nodeColumns(paths []string) (map[string]nodeColumn, error) {
	var regular []string
	for _, path := range paths {
		if isRegularFile(path) { // a pipe cannot be read again
			regular = append(regular, path)
		}
	}
	files, err := readNodeFiles(regular)
	if err != nil {
		return nil, err
	}
	groups := slices.DeleteFunc(groupFiles(files), func(group []nodeSummary) bool {
		return len(group) == 1 && !group[0].named
	})
	candidates := make([][]string, len(groups))
	named := make([]nodeSummary, len(groups))
	used := make([]map[string]int, 6)
	for i, group := range groups {
		n := group[max(0, slices.IndexFunc(group, func(f nodeSummary) bool { return f.named }))]
		for _, f := range group {
			if n.RSName == "" {
				n.RSName = f.RSName
			}
			if n.self == "" {
				n.self = f.self
			}
		}
		named[i] = n
		set, self := n.HostPort, n.HostPort
		if n.RSName != "" {
			set = n.RSName + "/" + n.HostPort
		}
		if n.self != "" {
			self = n.self
		}
		candidates[i] = []string{n.Hostname, n.Hostname + ":" + portOf(n.HostPort), n.HostPort, set, self, displayPath(n.LogFile)}
		for level, c := range candidates[i] {
			if used[level] == nil {
				used[level] = map[string]int{}
			}
			used[level][strings.ToLower(c)]++
		}
	}
	nodes := map[string]nodeColumn{}
	for i, group := range groups {
		level := 0
		for level < len(used)-1 && used[level][strings.ToLower(candidates[i][level])] > 1 {
			level++
		}
		for _, f := range group {
			nodes[f.LogFile] = nodeColumn{named[i], utils.StripControls(candidates[i][level])}
		}
	}
	return nodes, nil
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

func portOf(hostPort string) string {
	_, port := utils.SplitHostPort(hostPort)
	return port
}

// sameHostPort compares two host:port values. One of them can lack the domain.
func sameHostPort(a, b string) bool {
	hostA, portA := utils.SplitHostPort(strings.ToLower(a))
	hostB, portB := utils.SplitHostPort(strings.ToLower(b))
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
	if portOf(newer.HostPort) == "" && older.HostPort != "" {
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
