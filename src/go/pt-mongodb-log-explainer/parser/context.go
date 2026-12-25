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

package parser

import (
	"fmt"
	"net"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/translate"
	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/utils"
)

// ScanContext holds identity inferred from a single log file.
// ServerHost/ServerPort describe this mongod/mongos instance (for timeline columns).
// ClientIP is the last remote peer from "connection accepted" and is not used for HostPort().
// SourcePath is the log file path (used as a stable node label when hostname is not parsed yet).
type ScanContext struct {
	SourcePath string
	Label      string // node label until the host name is known, see FallbackLabels
	ServerHost string
	ServerPort string
	ServerIP   string // first public address from bindIp or the net.bindIp option
	BindIPs    []string
	ClientIP   string
	RSName     string
	Version    string
	Process    string // mongod | mongos | ""
	MeHostPort string // from JSON attr "host": "h:port"
	Members    []Member
	State      string // last replica set state this node reported for itself
	// Last migration identity seen in this file, used to fill namespace and
	// migrationId on later donor lines that omit those fields.
	LastMigrationNS    string
	LastMigrationID    string
	LastMigrationRange string
	// Chunk ranges of moveChunk.commit and moveChunk.error lines whose end is not logged yet.
	EndedRanges []string
}

var (
	reHostEq         = regexp.MustCompile(`(?i)\bhost=([a-zA-Z0-9._:%\[\]-]+)`)
	rePortEq         = regexp.MustCompile(`(?i)\bport=([0-9]{2,6})\b`)
	reMongoStart     = regexp.MustCompile(`(?i)MongoDB starting.*host=([a-zA-Z0-9._:%\[\]-]+)`)
	reReplSet        = regexp.MustCompile(`(?i)(?:replSet:\s*"([^"]+)"|--replSet[=\s]+([a-zA-Z0-9_-]{2,64})|replSetRequestVotes:.*?setName:\s*"([^"]+)"|replica set ([a-zA-Z0-9_-]+) (?:starting up|with [0-9]+ members)|quorum check succeeded for replica set ([a-zA-Z0-9_-]+))`)
	reVersion        = regexp.MustCompile(`(?i)db version v([0-9]+\.[0-9]+\.[0-9]+)`)
	reMongos         = regexp.MustCompile(`(?i)\bmongos\b`)
	reConnFrom       = regexp.MustCompile(`(?i)connection accepted from ([0-9.]+):([0-9]+)`)
	rePIDPortHost    = regexp.MustCompile(`(?i)pid=\d+\s+port=([0-9]{2,6})\s+64-bit\s+host=([a-zA-Z0-9._:%\[\]-]+)`)
	reReplSetName    = regexp.MustCompile(`(?i)replSetName:\s*"([^"]+)"`)
	reRSConfigID     = regexp.MustCompile(`(?i)(?:Replica Set Config:|New replica set config in use:)\s*\{\s*_id:\s*"([^"]+)"`)
	reTextMember     = regexp.MustCompile(`_id:\s*([0-9]+),\s*host:\s*"([^"]+)"`)
	reTextMemberLine = regexp.MustCompile(`\bmember _id:\s*([0-9]+)\s+host:\s*"([^"]+)"`)
	reBindIPList     = regexp.MustCompile(`(?i)bindIp"?:\s*"([^"]+)"`)
	reBindIP         = regexp.MustCompile(`(?i)bindIp[^0-9]*([0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3})`)
)

// noteState remembers this node's own state. Lines about a peer are ignored.
func (s *ScanContext) noteState(eventType, details string) {
	switch eventType {
	case "PROCESS_START":
		s.State = ""
	case "PRIMARY_TRANSITION":
		s.State = "PRIMARY"
	case "SECONDARY_TRANSITION":
		s.State = "SECONDARY"
	case "MEMBER_STATE":
		if i := strings.Index(details, "newState="); i >= 0 && !strings.Contains(details, "peer=") {
			s.State, _, _ = strings.Cut(details[i+len("newState="):], " ")
		}
	}
}

// HostPort returns this server's host:port for display (not client addresses).
func (s *ScanContext) HostPort() string {
	if s.MeHostPort != "" {
		return s.MeHostPort
	}
	if s.ServerHost != "" && s.ServerPort != "" {
		return s.ServerHost + ":" + s.ServerPort
	}
	if s.ServerHost != "" {
		return s.ServerHost
	}
	return ""
}

// NodeLabel prefers a short server hostname. IPv4 addresses stay whole.
// When the hostname is still unknown, the label is the parent directory plus
// the file name, so /node-a/mongod.log and /node-b/mongod.log stay distinct.
// The full path remains on the event as SourceFile.
func (s *ScanContext) NodeLabel() string {
	if s.ServerHost != "" {
		return shortHost(s.ServerHost)
	}
	if s.Label != "" {
		return s.Label
	}
	if s.SourcePath != "" {
		return shortPathLabel(s.SourcePath)
	}
	return "unknown"
}

// FallbackLabels returns the label of each path for a file that never names its host.
// Short labels that would be equal for different files are replaced by the full path.
func FallbackLabels(paths []string) map[string]string {
	users := map[string]map[string]bool{}
	for _, p := range paths {
		short := shortPathLabel(p)
		if users[short] == nil {
			users[short] = map[string]bool{}
		}
		users[short][filepath.Clean(p)] = true
	}
	labels := make(map[string]string, len(paths))
	for _, p := range paths {
		labels[p] = shortPathLabel(p)
		if len(users[labels[p]]) > 1 {
			labels[p] = stripControls(p)
		}
	}
	return labels
}

func shortHost(h string) string {
	if net.ParseIP(h) != nil || strings.HasPrefix(h, "[") {
		return h
	}
	if i := strings.IndexByte(h, '.'); i > 0 {
		return h[:i]
	}
	return h
}

func shortPathLabel(path string) string {
	path = stripControls(path)
	base := strings.TrimSuffix(filepath.Base(path), ".log")
	dir := filepath.Base(filepath.Dir(path))
	if dir != "" && dir != "." && dir != string(filepath.Separator) {
		return dir + "/" + base
	}
	return base
}

// UpdateFromText extracts identity hints from a plain-text mongod line.
func (s *ScanContext) UpdateFromText(line string) {
	if reMongos.MatchString(line) {
		s.Process = "mongos"
	}
	if m := reMongoStart.FindStringSubmatch(line); len(m) > 1 {
		s.ServerHost, _ = utils.SplitHostPort(m[1])
		if s.Process == "" {
			s.Process = "mongod"
		}
	}
	if m := rePIDPortHost.FindStringSubmatch(line); len(m) > 2 {
		s.ServerPort = m[1]
		s.ServerHost, _ = utils.SplitHostPort(m[2])
		if s.Process == "" {
			s.Process = "mongod"
		}
	}
	if m := reHostEq.FindStringSubmatch(line); len(m) > 1 {
		// startup / control lines: host= is this node
		if strings.Contains(strings.ToLower(line), "mongodb starting") ||
			strings.Contains(strings.ToLower(line), "control") ||
			strings.Contains(strings.ToLower(line), "initandlisten") {
			s.ServerHost, _ = utils.SplitHostPort(m[1])
		}
	}
	if m := rePortEq.FindStringSubmatch(line); len(m) > 1 {
		if strings.Contains(strings.ToLower(line), "mongodb starting") ||
			strings.Contains(strings.ToLower(line), "control") ||
			strings.Contains(strings.ToLower(line), "initandlisten") ||
			strings.Contains(strings.ToLower(line), "waiting for connections") {
			s.ServerPort = m[1]
		}
	}
	// Other lines name replica sets too, but mongos and shards write them about the
	// sets they monitor.
	if m := reReplSet.FindStringSubmatch(line); m != nil {
		s.RSName = strings.Join(m[1:], "") // only one of the groups matches
	}
	if m := reReplSetName.FindStringSubmatch(line); len(m) > 1 {
		s.RSName = m[1]
	}
	low := strings.ToLower(line)
	if strings.Contains(low, "db version v") {
		if m := reVersion.FindStringSubmatch(line); len(m) > 1 {
			s.Version = m[1]
		}
	}
	if m := reConnFrom.FindStringSubmatch(line); len(m) > 1 {
		s.ClientIP = m[1]
	}
	if m := reRSConfigID.FindStringSubmatch(line); len(m) > 1 {
		s.RSName = m[1]
	}
	if strings.Contains(low, "new replica set config in use:") || strings.Contains(low, "replica set config:") {
		if found := reTextMember.FindAllStringSubmatch(line, -1); len(found) > 0 {
			s.Members = s.Members[:0]
			for _, m := range found {
				s.Members = append(s.Members, Member{ID: m[1], Host: m[2]})
			}
		}
	}
	if m := reTextMemberLine.FindStringSubmatch(line); m != nil {
		s.Members = append(s.Members, Member{ID: m[1], Host: m[2]})
	}
	if m := reBindIPList.FindStringSubmatch(line); len(m) > 1 {
		s.setBindIPs(m[1])
	} else if m := reBindIP.FindStringSubmatch(line); len(m) > 1 {
		s.setBindIPs(m[1])
	}
}

func (s *ScanContext) setServer(hostPort string) {
	host, port := utils.SplitHostPort(hostPort)
	s.ServerHost = host
	if port != "" {
		s.ServerPort = port
		s.MeHostPort = host + ":" + port
	}
}

// UpdateFromJSONAttr merges common JSON log attr fields into context.
func (s *ScanContext) UpdateFromJSONAttr(attr map[string]interface{}, msg, c string) {
	if attr == nil {
		return
	}
	lc := strings.ToLower(c)
	lm := strings.ToLower(msg)

	// Only trust attr["host"] for this node's identity from startup/control lines,
	// not from replication config lines that list all members.
	isStartupLine := lc == "control" || strings.Contains(lm, "mongod startup") ||
		strings.Contains(lm, "mongos startup") || strings.Contains(lm, "mongodb starting") ||
		strings.Contains(lm, "options")
	if h, ok := attr["host"].(string); ok && isStartupLine && h != "" {
		s.setServer(h)
	}
	if p, ok := attr["port"]; ok && isStartupLine {
		port := jsonPortString(p)
		if port != "" {
			s.ServerPort = port
			if s.ServerHost != "" {
				s.MeHostPort = s.ServerHost + ":" + port
			}
		}
	}
	// attr.setName is not used: mongos and shards log it for the sets they monitor.
	if v, ok := attr["version"].(string); ok {
		s.Version = v
	}
	// "Build Info" line: attr.buildInfo.version
	if bi, ok := attr["buildInfo"].(map[string]interface{}); ok {
		if v, ok := bi["version"].(string); ok && v != "" {
			s.Version = v
		}
	}
	// "Options set by command line" line: attr.options.replication, attr.options.net.*
	if opts, ok := attr["options"].(map[string]interface{}); ok {
		if repl, ok := opts["replication"].(map[string]interface{}); ok {
			// The command line gives replSet, a config file gives replSetName.
			for _, key := range []string{"replSet", "replSetName"} {
				if rs, ok := repl[key].(string); ok && rs != "" {
					s.RSName = rs
				}
			}
		}
		if netObj, ok := opts["net"].(map[string]interface{}); ok {
			if bindIP, ok := netObj["bindIp"].(string); ok {
				s.setBindIPs(bindIP)
			}
			if p, ok := netObj["port"]; ok {
				port := jsonPortString(p)
				if port != "" {
					s.ServerPort = port
					if s.ServerHost != "" {
						s.MeHostPort = s.ServerHost + ":" + port
					}
				}
			}
		}
	}
	// Shards and config servers log the same field for the mongos that connects to them.
	if mongos, ok := attr["mongos"].(map[string]interface{}); ok && s.Process == "mongos" {
		if h, ok := mongos["host"].(string); ok && h != "" && s.ServerHost == "" {
			s.setServer(h)
		}
	}
	if doc, ok := attr["doc"].(map[string]interface{}); ok {
		if mongos, ok := doc["mongos"].(map[string]interface{}); ok && s.Process == "mongos" {
			if h, ok := mongos["host"].(string); ok && h != "" && s.ServerHost == "" {
				s.setServer(h)
			}
		}
	}
	if netObj, ok := attr["net"].(map[string]interface{}); ok {
		if bindIP, ok := netObj["bindIp"].(string); ok {
			s.setBindIPs(bindIP)
		}
	}
	// "New replica set config in use" line: attr.config._id
	if cfg, ok := attr["config"].(map[string]interface{}); ok {
		if rsID, ok := cfg["_id"].(string); ok && rsID != "" && s.RSName == "" {
			s.RSName = rsID
		}
		if members, ok := cfg["members"].([]interface{}); ok {
			s.Members = s.Members[:0]
			for _, raw := range members {
				m, ok := raw.(map[string]interface{})
				if !ok {
					continue
				}
				host, _ := m["host"].(string)
				s.Members = append(s.Members, Member{ID: jsonMemberID(m["_id"]), Host: host})
			}
		}
	}
	if lc == "control" && strings.Contains(lm, "mongos") {
		s.Process = "mongos"
	}
	if lc == "control" && strings.Contains(lm, "mongod") {
		s.Process = "mongod"
	}
}

// FlushToTranslateDB pushes identity accumulated during parsing into the translate
// maps so that whois can resolve hostnames, host:port, and replica set names.
func (s *ScanContext) FlushToTranslateDB(ts time.Time) {
	name := s.NodeLabel()
	hp := s.HostPort()
	if name != "" && name != "unknown" {
		if hp != "" {
			translate.AddHostPortToNodeName(hp, name, ts)
		}
		if s.RSName != "" {
			translate.AddNodeNameToRSName(name, s.RSName, ts)
		}
		for _, ip := range s.BindIPs {
			translate.AddIPToNodeName(ip, name, ts)
		}
		s.registerConfigMembers(ts)
	}
}

func (s *ScanContext) setBindIPs(bindIP string) {
	ips := splitBindIPs(bindIP)
	if len(ips) == 0 {
		return
	}
	s.BindIPs = ips
	s.ServerIP = ips[0]
}

func splitBindIPs(bindIP string) []string {
	var out []string
	for _, part := range strings.Split(bindIP, ",") {
		ip := strings.TrimSpace(part)
		// bindIp also accepts host names, "*" and socket paths.
		if parsed := net.ParseIP(ip); parsed == nil || parsed.IsLoopback() || parsed.IsUnspecified() {
			continue
		}
		out = append(out, ip)
	}
	return out
}

// registerConfigMembers records the replica set members seen in this log. They are
// peers, including this node, and are registered only in the lookup tables.
func (s *ScanContext) registerConfigMembers(ts time.Time) {
	for _, m := range s.Members {
		host := m.Host
		if host == "" {
			continue
		}
		name, _ := utils.SplitHostPort(host)
		name = shortHost(name)
		translate.AddHostPortToNodeName(host, name, ts)
		if s.RSName != "" {
			translate.AddNodeNameToRSName(name, s.RSName, ts)
		}
		if s.RSName != "" && m.ID != "" {
			translate.AddHashToNodeName(s.RSName+"/"+m.ID, name, ts)
		}
	}
}

// Member is one replica-set config member.
type Member struct {
	ID   string
	Host string
}

func jsonMemberID(v interface{}) string {
	switch x := v.(type) {
	case float64:
		return fmt.Sprintf("%.0f", x)
	case string:
		return x
	default:
		return ""
	}
}

func jsonPortString(v interface{}) string {
	switch x := v.(type) {
	case float64:
		return fmt.Sprintf("%.0f", x)
	case int:
		return fmt.Sprintf("%d", x)
	case int64:
		return fmt.Sprintf("%d", x)
	case string:
		return x
	default:
		return ""
	}
}
