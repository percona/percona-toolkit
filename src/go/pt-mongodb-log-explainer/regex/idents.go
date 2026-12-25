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

package regex

import (
	"regexp"
	"strings"
	"time"

	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/translate"
	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/types"
	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/utils"
)

func init() {
	setType(types.IdentRegexType, IdentsMap)
}

var IdentsMap = types.RegexMap{
	// RegexMongoVersion captures the SERVER version only from authoritative
	// contexts: the legacy "db version vX.Y.Z" startup line and the structured
	// (JSON) Build Info field "buildInfo":{"version":"X.Y.Z"}. It deliberately
	// anchors to those prefixes so it cannot incorrectly capture unrelated number triples
	// such as the 127.0.0.1 loopback IP, an OS release (e.g. 2023.9.20250929),
	// or a client driver version ("driver":{"version":"1.17.4"}).
	"RegexMongoVersion": &types.LogRegex{
		Regex:         regexp.MustCompile(`(?i)db version v[0-9]|"buildInfo"\s*:\s*\{\s*"version"`),
		InternalRegex: regexp.MustCompile(`(?i)(?:db version v|"buildInfo"\s*:\s*\{\s*"version"\s*:\s*"v?)(?P<ver>[0-9]+\.[0-9]+\.[0-9]+[-.0-9A-Za-z]*)`),
		Handler: func(submatches map[string]string, logCtx types.LogCtx, _ string, _ time.Time) (types.LogCtx, types.LogDisplayer) {
			v := submatches["ver"]
			if v != "" {
				logCtx.Version = v
			}
			return logCtx, types.SimpleDisplayer("version " + v)
		},
		Verbosity: types.DebugContext,
	},

	"RegexMongosHost": &types.LogRegex{
		Regex:         regexp.MustCompile(`"mongos"\s*:\s*\{[^}]*"host"\s*:|"ctx"\s*:\s*"mongosMain"`),
		InternalRegex: regexp.MustCompile(`"mongos"\s*:\s*\{[^}]*"host"\s*:\s*"(?P<h>[^"]+)"|"ctx"\s*:\s*"mongosMain"`),
		Handler: func(submatches map[string]string, logCtx types.LogCtx, _ string, date time.Time) (types.LogCtx, types.LogDisplayer) {
			h := submatches["h"]
			if h == "" {
				logCtx.Mongos = true
				return logCtx, nil
			}
			h, _ = utils.SplitHostPort(h)
			h = utils.ShortNodeName(h)
			if h == "" {
				return logCtx, nil
			}
			// Shard and config server logs also record the mongos that connects to them.
			if !logCtx.Mongos || len(logCtx.OwnNames) > 0 {
				return logCtx, nil
			}
			logCtx.AddOwnName(h, date)
			return logCtx, types.SimpleDisplayer("mongos " + h)
		},
		Verbosity: types.DebugContext,
	},

	"RegexStartupHost": &types.LogRegex{
		Regex:         regexp.MustCompile(`(?i)MongoDB starting|"Process Details"|pid=[0-9]+ port=[0-9]+ 64-bit host=`),
		InternalRegex: regexp.MustCompile(`(?i)(?:"host"\s*:\s*"|host=)(?P<h>[a-zA-Z0-9._:%\[\]-]+)`),
		Handler: func(submatches map[string]string, logCtx types.LogCtx, line string, date time.Time) (types.LogCtx, types.LogDisplayer) {
			h, _ := utils.SplitHostPort(submatches["h"])
			h = utils.ShortNodeName(h)
			// A logged query can contain the same words. The other two lines are written at
			// the top of the new file when the log is rotated.
			msg := logMessage(line)
			if h == "" || !(strings.HasPrefix(msg, "mongodb starting") || msg == "process details" || strings.HasPrefix(msg, "pid=")) {
				return logCtx, nil
			}
			logCtx.AddOwnName(h, date)
			if m := startupPortRE.FindStringSubmatch(line); len(m) > 1 {
				logCtx.Port = m[1]
			}
			return logCtx, types.SimpleDisplayer("host " + h)
		},
		Verbosity: types.DebugContext,
	},

	"RegexWaitingForConnections": &types.LogRegex{
		Regex:         regexp.MustCompile(`(?i)waiting for connections`),
		InternalRegex: regexp.MustCompile(`(?i)(port|\"port\")\D*(?P<port>[0-9]{2,6})`),
		Handler: func(submatches map[string]string, logCtx types.LogCtx, _ string, date time.Time) (types.LogCtx, types.LogDisplayer) {
			p := submatches["port"]
			if p == "" {
				return logCtx, nil
			}
			return logCtx, types.SimpleDisplayer("listening port " + p)
		},
		Verbosity: types.DebugContext,
	},

	"RegexBindIP": &types.LogRegex{
		Regex:         regexp.MustCompile(`(?i)bindIp.*[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+`),
		InternalRegex: regexp.MustCompile(`bindIp[^0-9]*(?P<` + groupHost + `>[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3})`),
		Handler: func(_ map[string]string, logCtx types.LogCtx, line string, date time.Time) (types.LogCtx, types.LogDisplayer) {
			ips := publicBindIPs(line)
			if len(ips) == 0 {
				return logCtx, nil
			}
			for _, ip := range ips {
				logCtx.AddOwnIP(ip, date)
			}
			return logCtx, types.SimpleDisplayer("bind " + strings.Join(ips, ","))
		},
		Verbosity: types.DebugContext,
	},

	// RegexConnectionAccepted captures peer IPs from both the legacy text form
	// ("connection accepted from IP:PORT") and the structured (JSON) form
	// ("msg":"Connection accepted","attr":{"remote":"IP:PORT"}). Loopback peers
	// carry no cluster-identity value and are skipped.
	"RegexConnectionAccepted": &types.LogRegex{
		Regex:         regexp.MustCompile(`(?i)connection accepted`),
		InternalRegex: regexp.MustCompile(`(?i)(?:from |"remote"\s*:\s*")(?P<` + groupHost + `>[0-9.]+):(?P<` + groupPort + `>[0-9]+)`),
		Handler: func(submatches map[string]string, logCtx types.LogCtx, _ string, date time.Time) (types.LogCtx, types.LogDisplayer) {
			ip := submatches[groupHost]
			if ip == "" || ip == "127.0.0.1" {
				return logCtx, nil
			}
			translate.AddPeerIP(ip, date)
			return logCtx, types.SimpleDisplayer("peer " + ip)
		},
		Verbosity: types.DebugContext,
	},

	"RegexConfigHost": &types.LogRegex{
		Regex:         regexp.MustCompile(`\"host\"\s*:\s*\"`),
		InternalRegex: regexp.MustCompile(`\"host\"\s*:\s*\"(?P<h>\[[0-9a-zA-Z:.%]+\]|[a-zA-Z0-9._-]+):(?P<p>[0-9]{2,6})\"`),
		Handler: func(submatches map[string]string, logCtx types.LogCtx, _ string, date time.Time) (types.LogCtx, types.LogDisplayer) {
			h := utils.ShortNodeName(submatches["h"])
			hostport := h + ":" + submatches["p"]
			// Config members are peers, including this node. Record them for whois
			// only. Adding them as this node's own name merges distinct servers.
			translate.AddHostPortToNodeName(hostport, h, date)
			return logCtx, types.SimpleDisplayer("cfg member " + hostport)
		},
		Verbosity: types.DebugContext,
	},

	"RegexReplSetName": &types.LogRegex{
		Regex:         regexp.MustCompile(`(?i)replSetName|replSet\s*[:=]|"replSet"\s*:|replica set name`),
		InternalRegex: regexp.MustCompile(`(?i)(?:replSetName|replSet|"replSet"|replica set name)[^a-zA-Z0-9_]+(?P<rs>[a-zA-Z0-9_-]{2,64})`),
		Handler: func(submatches map[string]string, logCtx types.LogCtx, _ string, date time.Time) (types.LogCtx, types.LogDisplayer) {
			rs := submatches["rs"]
			if !plausibleReplicaSetName(rs) {
				return logCtx, nil
			}
			return logCtx, types.SimpleDisplayer("replSet " + rs)
		},
		Verbosity: types.DebugContext,
	},

	"RegexMemberIDHost": &types.LogRegex{
		Regex:         regexp.MustCompile(`(?i)("_id"\s*:\s*[0-9]+.*"_?host"|member.*_id.*host)`),
		InternalRegex: regexp.MustCompile(`(?i)(?:"_id"\s*:\s*|_id:\s*)(?P<mid>[0-9]+).*?(?:"host"\s*:\s*|host:\s*)\"(?P<h>\[[0-9a-zA-Z:.%]+\]|[a-zA-Z0-9._-]+):(?P<p>[0-9]{2,6})\"`),
		Handler: func(submatches map[string]string, logCtx types.LogCtx, line string, date time.Time) (types.LogCtx, types.LogDisplayer) {
			h := utils.ShortNodeName(submatches["h"])
			mid := submatches["mid"]
			// Every replica set has a member 0, so an _id is stored only with its set.
			if m := configSetRE.FindStringSubmatch(line); m != nil {
				translate.AddHashToNodeName(m[1]+"/"+mid, h, date)
			}
			return logCtx, types.SimpleDisplayer("member " + mid + " " + h)
		},
		Verbosity: types.DebugContext,
	},

	"RegexElectionObjectId": &types.LogRegex{
		Regex:         regexp.MustCompile(`ObjectId\('\s*[a-fA-F0-9]{24}\s*'\)`),
		InternalRegex: regexp.MustCompile(`ObjectId\('\s*(?P<oid>[a-fA-F0-9]{24})\s*'\)`),
		Handler: func(submatches map[string]string, logCtx types.LogCtx, line string, date time.Time) (types.LogCtx, types.LogDisplayer) {
			// Collection epochs and other ObjectId values are not node identities.
			low := strings.ToLower(line)
			if !strings.Contains(low, "election") && !strings.Contains(low, "replicasetid") {
				return logCtx, nil
			}
			oid := strings.ToLower(submatches["oid"])
			logCtx.AddOwnHash(oid, date)
			return logCtx, types.SimpleDisplayer("id " + oid[:8])
		},
		Verbosity: types.DebugContext,
	},
}

var configSetRE = regexp.MustCompile(`(?i)(?:"?config"?|in use|set config)\s*:\s*\{\s*"?_id"?\s*:\s*"([^"]+)"`)
var startupPortRE = regexp.MustCompile(`(?:"port"\s*:\s*|\bport=)([0-9]+)`)
var bindIPListRE = regexp.MustCompile(`(?i)bindIp"?\s*:\s*"([^"]+)"`)
var bindIPv4RE = regexp.MustCompile(`[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}`)

// publicBindIPs returns the addresses this server listens on, without loopback.
// A value such as "127.0.0.1,172.29.0.50" must not stop at the loopback address.
func publicBindIPs(line string) []string {
	var out []string
	if m := bindIPListRE.FindStringSubmatch(line); len(m) > 1 {
		line = m[1]
	} else if i := strings.Index(strings.ToLower(line), "bindip"); i >= 0 {
		line = bindIPv4RE.FindString(line[i:])
	} else {
		return nil
	}
	for _, ip := range bindIPv4RE.FindAllString(line, -1) {
		if ip != "0.0.0.0" && ip != "127.0.0.1" {
			out = append(out, ip)
		}
	}
	return out
}

// plausibleReplicaSetName rejects collection names that the old loose regex
// captured after the words "replica set", such as aware and minvalid.
func plausibleReplicaSetName(rs string) bool {
	if rs == "" {
		return false
	}
	switch strings.ToLower(rs) {
	case "initiate", "config", "member", "starting", "state", "name",
		"aware", "minvalid", "oplogtruncateafterpoint", "system", "replset",
		"me", "startup_log", "oplog":
		return false
	}
	return true
}
