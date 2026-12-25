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
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/regex"
	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/types"
	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/utils"
)

var reSlowMS = regexp.MustCompile(`(?i)([0-9]{3,})ms\s*$`)
var reElectionWord = regexp.MustCompile(`(?i)\belection\b`)
var reMemberStateLine = regexp.MustCompile(`(?i)Replica Set Member State:\s*([A-Z0-9_]+)`)
var reTextPrefix = regexp.MustCompile(`^\S+\s+[DFEWI][0-9]?\s+(\S+)\s+\[[^\]]*\]\s+`)
var reTextPeerState = regexp.MustCompile(`(?i)Member (\S+) is now in state (?:RS_)?([A-Z0-9]+)`)
var reTextOwnState = regexp.MustCompile(`(?i)transition to ([A-Z0-9]+) from ([A-Z0-9]+)`)
var reJSONPeerDown = regexp.MustCompile(`(?i)member is now in state (?:RS_)?([A-Z0-9]+)`)
var reFailedAttempts = regexp.MustCompile(`failedinitialsyncattempts"?\s*[:=]\s*[0-9]+`)
var reRequestRange = regexp.MustCompile(`ns: [^\s,]+, (\[.*\)),`)
var reRequestNS = regexp.MustCompile(`(?:^|\s)ns: ([^\s,]+)`)

func textHasElectionNoise(low string) bool {
	return strings.Contains(low, "electiontimeout") || strings.Contains(low, "electiontimeoutmillis") ||
		strings.Contains(low, "not starting an election") || strings.Contains(low, "replset.election")
}

// isDataComponent reports legacy components whose message quotes user namespaces
// and commands. Words such as "election" or "rollback" in them name a collection
// or a field, not a replica set event.
func isDataComponent(component string) bool {
	switch component {
	case "COMMAND", "WRITE", "INDEX", "QUERY", "STORAGE":
		return true
	}
	return false
}

// isStepDown matches the lines a primary writes when it steps down.
func isStepDown(low string, ctx *ScanContext) bool {
	if isStepDownAttempt(low) {
		return ctx.State == "" || ctx.State == "PRIMARY"
	}
	return strings.Contains(low, "stepped down") ||
		(strings.Contains(low, "stepping down") && strings.Contains(low, "primary"))
}

// isStepDownAttempt matches lines that do not prove a step down: the command can
// fail, and every node writes the shutdown line. See ConfirmStepDowns.
func isStepDownAttempt(low string) bool {
	return strings.HasPrefix(low, "attempting to step down") ||
		strings.HasPrefix(low, "stepping down the replicationcoordinator")
}

func isStepDownLine(raw string) bool {
	low := strings.ToLower(raw)
	return strings.Contains(low, "attempting to step down") || strings.Contains(low, "stepping down the replicationcoordinator")
}

// ConfirmStepDowns keeps a tentative step down only when this node then leaves the
// PRIMARY state. evts holds the events of one file in log order. This also works for
// rotated logs that do not show the node becoming primary.
func ConfirmStepDowns(evts []*types.StructuredEvent) {
	for i, ev := range evts {
		if !ev.Tentative {
			continue
		}
		confirmed := false
		for _, next := range evts[i+1:] {
			if next.EventType == "STEPDOWN" {
				break
			}
			if next.EventType == "SECONDARY_TRANSITION" || (next.EventType == "MEMBER_STATE" && !strings.Contains(next.Details, "peer=")) {
				confirmed = strings.Contains(next.Details, "oldState=PRIMARY") || strings.Contains(strings.ToLower(next.Raw), "from primary")
				break
			}
		}
		if !confirmed {
			ev.EventType, ev.Category, ev.Status = "REPL", types.CatReplication, types.StatusInfo
		}
	}
}

func rollbackStatus(low string) types.EventStatus {
	switch {
	case strings.Contains(low, "rollback successful"), strings.Contains(low, "rollback complete"), strings.Contains(low, "rollback finished"):
		return types.StatusSuccess
	case strings.Contains(low, "rollback failed"), strings.Contains(low, "rollback cannot"),
		strings.Contains(low, "unable to complete rollback"), strings.Contains(low, "unrecoverable"):
		return types.StatusFailure
	}
	return types.StatusWarn
}

func isElectionLost(low string) bool {
	return strings.Contains(low, "lost election") || strings.Contains(low, "lost dry run election")
}

func isQuorumLoss(low string) bool {
	return strings.Contains(low, "can't see a majority of the set") ||
		(strings.Contains(low, "not enough") && strings.Contains(low, "majority"))
}

// peerState returns the event for a state change this node saw on another member.
func peerState(peer, state string) (string, types.EventCategory, types.EventStatus, string) {
	state = strings.TrimPrefix(strings.ToUpper(state), "RS_")
	details := "state=" + state
	if peer != "" {
		details = "peer=" + peer + " " + details
	}
	if state == "DOWN" {
		return "MEMBER_UNREACHABLE", types.CatTopology, types.StatusFailure, details
	}
	return "MEMBER_STATE", types.CatRole, types.StatusInfo, details
}

func textMentionsRealElection(low string) bool {
	if textHasElectionNoise(low) {
		return false
	}
	return reElectionWord.MatchString(low)
}

func jsonMentionsRealElection(lm string) bool {
	if strings.Contains(lm, "electiontimeout") || strings.Contains(lm, "electiontimeoutmillis") ||
		strings.Contains(lm, "not starting an election") {
		return false
	}
	if strings.Contains(lm, "election") && strings.Contains(lm, "succeed") {
		return true
	}
	if strings.Contains(lm, "election") && (strings.Contains(lm, "fail") || strings.Contains(lm, "abort")) {
		return true
	}
	return reElectionWord.MatchString(lm)
}

func isOplogReplicationLine(low string) bool {
	return strings.Contains(low, "oplog.rs") || strings.Contains(low, "local.oplog")
}

// IsJSONLine returns true if the line looks like a MongoDB structured JSON log record.
func IsJSONLine(line string) bool {
	s := strings.TrimSpace(line)
	return len(s) > 1 && s[0] == '{' && s[len(s)-1] == '}'
}

// ParseLine turns one log line into a structured event when it matches known patterns.
func ParseLine(path, line string, ctx *ScanContext) *types.StructuredEvent {
	line = strings.TrimSpace(line)
	if line == "" {
		return nil
	}
	if ctx.SourcePath == "" {
		ctx.SourcePath = path
	}
	if IsJSONLine(line) {
		return parseJSONLine(path, line, ctx)
	}
	if line[0] == '{' {
		return nil // a JSON record cut in the middle
	}
	line = stripControls(line)
	ctx.UpdateFromText(line)
	return parseTextLine(path, line, ctx)
}

func parseJSONLine(path, line string, ctx *ScanContext) *types.StructuredEvent {
	var root map[string]interface{}
	if err := json.Unmarshal([]byte(line), &root); err != nil {
		return nil
	}
	// JSON decoding turns \u001b into a real escape byte, so clean every value
	// before it can become a node name, replica set name, or event detail.
	stripControlsInMap(root)
	ts := extractJSONTime(root)
	if ts.IsZero() {
		if t, _, ok := regex.SearchDateFromLog(line); ok {
			ts = t
		}
	}
	if ts.IsZero() {
		return nil
	}
	msg, _ := root["msg"].(string)
	c, _ := root["c"].(string)
	attr, _ := root["attr"].(map[string]interface{})
	if thread, _ := root["ctx"].(string); thread == "mongosMain" {
		ctx.Process = "mongos"
	}
	ctx.UpdateFromJSONAttr(attr, msg, c)

	// The completion lines have no chunk range. moveChunk.commit, written before them, has it.
	if event, ok := attr["event"].(map[string]interface{}); ok && event["ns"] == ctx.LastMigrationNS {
		what, _ := event["what"].(string)
		detail, _ := event["details"].(map[string]interface{})
		if r := chunkRange(detail); r != "" && strings.HasPrefix(what, "moveChunk.") {
			ctx.LastMigrationRange = r
			if what == "moveChunk.commit" || what == "moveChunk.error" {
				ctx.EndedRanges = append(ctx.EndedRanges, r)
			}
		}
	}

	et, cat, st, details := classifyJSON(msg, c, attr, ctx)
	if et == "" {
		return nil
	}
	if et == "CHUNK_MIGRATION" {
		if strings.Contains(details, "phase=start") {
			ctx.LastMigrationNS = ""
			ctx.LastMigrationID = ""
			ctx.LastMigrationRange = ""
			ctx.EndedRanges = nil
		}
		details = enrichMigrationDetails(ctx, attr, details)
	}
	return finalizeEvent(path, line, ctx, ts, et, cat, st, details)
}

func extractJSONTime(root map[string]interface{}) time.Time {
	tv, ok := root["t"]
	if !ok {
		return time.Time{}
	}
	switch t := tv.(type) {
	case map[string]interface{}:
		if d, ok := t["$date"].(string); ok {
			for _, layout := range regex.DateLayouts {
				if tt, err := time.Parse(layout, d); err == nil {
					return tt
				}
			}
			if tt, err := time.Parse(time.RFC3339Nano, d); err == nil {
				return tt
			}
			if tt, err := time.Parse(time.RFC3339, d); err == nil {
				return tt
			}
		}
		if nested, ok := t["$date"].(map[string]interface{}); ok {
			if nl, ok := nested["$numberLong"].(string); ok {
				if ms, err := strconv.ParseInt(nl, 10, 64); err == nil {
					return time.UnixMilli(ms).UTC()
				}
			}
		}
	case string:
		if tt, err := time.Parse(time.RFC3339Nano, t); err == nil {
			return tt
		}
	}
	return time.Time{}
}

func classifyJSON(msg, c string, attr map[string]interface{}, ctx *ScanContext) (eventType string, category types.EventCategory, status types.EventStatus, details string) {
	lm := strings.ToLower(msg)
	lc := strings.ToLower(c)

	switch {
	case strings.Contains(lm, "waiting for connections"):
		return "NODE_LISTEN", types.CatNode, types.StatusInfo, msg
	case strings.Contains(lm, "mongodb starting"):
		return "PROCESS_START", types.CatNode, types.StatusSuccess, msg
	case ctx.Process == "mongos" && lm == "build info":
		// mongos never writes "MongoDB starting" or "Now exiting".
		return "PROCESS_START", types.CatNode, types.StatusSuccess, "mongos starting"
	case ctx.Process == "mongos" && lm == "shutting down":
		return "PROCESS_SHUTDOWN", types.CatFailure, types.StatusWarn, msg
	case strings.HasPrefix(lm, "shutting down the "):
		// One of the many subsystem lines of a clean stop, not an event of that subsystem.
		return "", "", types.StatusUnknown, ""
	case isProcessShutdown(lm):
		return "PROCESS_SHUTDOWN", types.CatFailure, types.StatusWarn, msg
	case strings.Contains(lm, "transition to primary"):
		return "PRIMARY_TRANSITION", types.CatRole, types.StatusSuccess, jsonAttrSummary(attr, msg)
	case isStepDown(lm, ctx):
		return "STEPDOWN", types.CatRole, types.StatusWarn, jsonAttrSummary(attr, msg)
	case isElectionLost(lm):
		details := msg
		if dry, ok := attr["isDryRun"]; ok {
			details = fmt.Sprintf("%s isDryRun=%v", msg, dry)
		}
		return "ELECTION_FAIL", types.CatRole, types.StatusFailure, details
	case strings.Contains(lm, "not running for primary") || strings.Contains(lm, "not becoming primary"):
		return "ELECTION", types.CatRole, types.StatusInfo, msg
	case strings.Contains(lm, "dry election"):
		return "ELECTION", types.CatRole, types.StatusInfo, jsonAttrSummary(attr, msg)
	case jsonMentionsRealElection(lm) && strings.Contains(lm, "succeed"):
		return "ELECTION_SUCCESS", types.CatRole, types.StatusSuccess, jsonAttrSummary(attr, msg)
	case jsonMentionsRealElection(lm) && (strings.Contains(lm, "fail") || strings.Contains(lm, "abort")):
		return "ELECTION_FAIL", types.CatRole, types.StatusFailure, jsonAttrSummary(attr, msg)
	case jsonMentionsRealElection(lm):
		return "ELECTION", types.CatRole, types.StatusInfo, jsonAttrSummary(attr, msg)
	case isRollback(lm):
		return "ROLLBACK", types.CatReplication, rollbackStatus(lm), jsonAttrSummary(attr, msg)
	case strings.Contains(lm, "no initial sync required"):
		return "", "", types.StatusUnknown, ""
	case strings.Contains(lm, "initial sync"):
		return "INITIAL_SYNC", types.CatReplication, initialSyncStatus(lm), jsonAttrSummary(attr, msg)
	case strings.Contains(lm, "heartbeat") && (strings.Contains(lm, "fail") || strings.Contains(lm, "timeout") || strings.Contains(lm, "error")):
		return "HEARTBEAT_FAIL", types.CatTopology, types.StatusFailure, jsonAttrSummary(attr, msg)
	case strings.Contains(lm, "heartbeat"):
		return "HEARTBEAT", types.CatTopology, types.StatusInfo, msg
	case strings.Contains(lm, "replica set state transition"):
		return "MEMBER_STATE", types.CatRole, types.StatusInfo, jsonAttrSummary(attr, msg)
	case strings.Contains(lm, "member is now in state"):
		peer, _ := attr["hostAndPort"].(string)
		state, _ := attr["newState"].(string)
		if m := reJSONPeerDown.FindStringSubmatch(msg); len(m) > 1 {
			state = m[1]
		}
		return peerState(peer, state)
	case strings.Contains(lm, "member is in new state"):
		peer, _ := attr["hostAndPort"].(string)
		state, _ := attr["newState"].(string)
		return peerState(peer, state)
	case strings.Contains(lm, "member") && (strings.Contains(lm, "added") || strings.Contains(lm, "join")):
		return "MEMBER_JOIN", types.CatTopology, types.StatusSuccess, jsonAttrSummary(attr, msg)
	case strings.Contains(lm, "member") && (strings.Contains(lm, "removed") || strings.Contains(lm, "left")):
		return "MEMBER_LEAVE", types.CatTopology, types.StatusWarn, jsonAttrSummary(attr, msg)
	case strings.HasPrefix(lm, "replsetinitiate admin command received"):
		return "RS_INITIATE", types.CatTopology, types.StatusSuccess, msg
	case lm == "new replica set config in use":
		return "RS_CONFIG", types.CatTopology, types.StatusInfo, configSummary(attr, msg)
	case strings.Contains(lm, "replset") && strings.Contains(lm, "reconfig"):
		return "RECONFIG", types.CatTopology, types.StatusInfo, msg

	// --- Replication: sync source changes and oplog ---
	case strings.Contains(lm, "changed sync source"):
		return "SYNC_SOURCE_CHANGE", types.CatReplication, types.StatusInfo, jsonAttrSummary(attr, msg)
	case strings.Contains(lm, "oplog window"):
		return "OPLOG_WINDOW", types.CatReplication, types.StatusWarn, jsonAttrSummary(attr, msg)
	case strings.Contains(lm, "repl writer") || (isOplogReplicationLine(lm) && strings.Contains(lm, "applied")):
		return "REPL_OPLOG", types.CatReplication, types.StatusInfo, shorten(msg, 160)
	case attr != nil && (attr["lag"] != nil || attr["replicationLag"] != nil):
		return "REPL_LAG", types.CatReplication, types.StatusWarn, jsonLagSummary(attr, msg)

	// --- Topology: quorum ---
	case isQuorumLoss(lm):
		return "QUORUM_LOSS", types.CatTopology, types.StatusFailure, msg
	case strings.Contains(lm, "quorum check") && strings.Contains(lm, "succeeded"):
		return "QUORUM_OK", types.CatTopology, types.StatusSuccess, msg

	// --- Topology: member unreachable ---
	case strings.Contains(lm, "not reachable") || (strings.Contains(lm, "member") && strings.Contains(lm, "down")):
		return "MEMBER_UNREACHABLE", types.CatTopology, types.StatusFailure, jsonAttrSummary(attr, msg)

	// --- Sharding: specific migration lifecycle (must precede generic chunk/balancer cases) ---
	case isMigrationFailure(lm, attr):
		return "CHUNK_MIGRATION", types.CatSharding, types.StatusFailure, "phase=abort " + jsonAttrSummary(attr, msg)
	case lc == "migrate" || strings.Contains(lm, "chunk migration") || strings.Contains(lm, "migration started") || strings.Contains(lm, "migration committed") || strings.Contains(lm, "migration aborted") || strings.Contains(lm, "migration finished") || strings.Contains(lm, "unregistering donate"):
		phase, st, ok := migrationPhase(lm)
		if !ok {
			return "SHARDING", types.CatSharding, types.StatusInfo, jsonAttrSummary(attr, msg)
		}
		return "CHUNK_MIGRATION", types.CatSharding, st, phase + " " + jsonAttrSummary(attr, msg)
	case strings.Contains(lm, "migration started"):
		return "CHUNK_MIGRATION", types.CatSharding, types.StatusInfo, "phase=start " + jsonAttrSummary(attr, msg)
	case strings.Contains(lm, "migration committed"):
		return "CHUNK_MIGRATION", types.CatSharding, types.StatusSuccess, "phase=complete " + jsonAttrSummary(attr, msg)
	case strings.Contains(lm, "migration aborted"):
		return "CHUNK_MIGRATION", types.CatSharding, types.StatusFailure, "phase=abort " + jsonAttrSummary(attr, msg)
	case strings.Contains(lm, "balancer enabled"):
		return "BALANCER", types.CatSharding, types.StatusSuccess, "action=enabled"
	case strings.Contains(lm, "balancer disabled"):
		return "BALANCER", types.CatSharding, types.StatusWarn, "action=disabled"
	case strings.Contains(lm, "balancer round"):
		return "BALANCER", types.CatSharding, types.StatusInfo, jsonAttrSummary(attr, msg)
	case strings.Contains(lm, "chunk") && (strings.Contains(lm, "move") || strings.Contains(lm, "migration")):
		return "CHUNK_MIGRATION", types.CatSharding, types.StatusInfo, jsonAttrSummary(attr, msg)
	case strings.Contains(lm, "balancer"):
		return "BALANCER", types.CatSharding, types.StatusInfo, msg

	// --- Failures: specific checks before generic NETWORK_ERROR ---
	case strings.Contains(lm, "dns resolution") || strings.Contains(lm, "dns lookup"):
		return "DNS_ERROR", types.CatFailure, types.StatusFailure, shorten(msg, 200)
	case strings.Contains(lm, "connection pool"):
		return "CONN_POOL_ERROR", types.CatFailure, types.StatusFailure, shorten(msg, 200)
	case strings.Contains(lm, "socket exception") || strings.Contains(lm, "socketexception"):
		return "SOCKET_ERROR", types.CatFailure, types.StatusFailure, shorten(msg, 200)
	case strings.Contains(lm, "write concern") || strings.Contains(lm, "writeconcernerror"):
		return "WRITE_CONCERN_ERROR", types.CatFailure, types.StatusFailure, jsonAttrSummary(attr, msg)
	case lc == "network" && (strings.Contains(lm, "error") || strings.Contains(lm, "fail") || strings.Contains(lm, "closed")):
		return "NETWORK_ERROR", types.CatFailure, types.StatusFailure, msg
	case strings.Contains(lm, "authentication failed") || strings.Contains(lm, "auth failed"):
		return "AUTH_FAILURE", types.CatFailure, types.StatusFailure, msg
	case strings.Contains(lm, "assert") || strings.Contains(lm, "fatal"):
		return "FATAL_ERROR", types.CatFailure, types.StatusFailure, msg

	// --- Performance ---
	case strings.Contains(lm, "slow query") || strings.Contains(lm, "command slow"):
		return "SLOW_QUERY", types.CatPerformance, types.StatusWarn, slowQuerySummary(attr, msg)
	case strings.Contains(lm, "index build") && strings.Contains(lm, "start") && !internalIndexNS(attr):
		return "INDEX_BUILD", types.CatPerformance, types.StatusInfo, "phase=start " + jsonAttrSummary(attr, msg)
	case strings.Contains(lm, "index build") && (strings.Contains(lm, "completed") || strings.Contains(lm, "done")) && !internalIndexNS(attr):
		return "INDEX_BUILD", types.CatPerformance, types.StatusSuccess, "phase=complete " + jsonAttrSummary(attr, msg)
	case strings.Contains(lm, "exceeded time limit") || strings.Contains(lm, "maxtimemsexpired"):
		return "OP_TIMEOUT", types.CatPerformance, types.StatusFailure, shorten(msg, 200)
	case strings.Contains(lm, "cursor") && strings.Contains(lm, "timed out"):
		return "CURSOR_TIMEOUT", types.CatPerformance, types.StatusWarn, shorten(msg, 200)
	}

	// Component-based fallback
	switch lc {
	case "repl":
		if strings.Contains(lm, "transition to") || strings.Contains(lm, "member state") {
			return "REPL_STATE", types.CatRole, types.StatusInfo, jsonAttrSummary(attr, msg)
		}
		if isOplogReplicationLine(lm) {
			return "REPL_OPLOG", types.CatReplication, types.StatusInfo, shorten(msg, 160)
		}
		return "REPL", types.CatReplication, types.StatusInfo, shorten(replDetails(attr, msg), 160)
	case "sharding", "shard":
		if isShardingMessage(lm) {
			return "SHARDING", types.CatSharding, types.StatusInfo, shorten(msg, 160)
		}
	case "write":
		if strings.Contains(lm, "slow") {
			return "SLOW_WRITE", types.CatPerformance, types.StatusWarn, msg
		}
	}
	return "", "", types.StatusUnknown, ""
}

func parseTextLine(path, line string, ctx *ScanContext) *types.StructuredEvent {
	ts, _, ok := regex.SearchDateFromLog(line)
	if !ok {
		return nil
	}
	component, msg := "", line
	if m := reTextPrefix.FindStringSubmatch(line); len(m) > 1 {
		component, msg = strings.ToUpper(m[1]), line[len(m[0]):]
	}
	low := regex.StripHosts(strings.ToLower(msg))
	replLine := regex.IsReplComponent(component)
	var et string
	var cat types.EventCategory
	var st types.EventStatus
	var details string

	if isStepDownAttempt(low) && !isStepDown(low, ctx) {
		return nil
	}
	if isDataComponent(component) && !isStepDownAttempt(low) {
		et, cat, st, details = classifyTextData(line, low)
		if et == "" {
			return nil
		}
		return finalizeEvent(path, line, ctx, ts, et, cat, st, details)
	}

	switch {
	case strings.HasPrefix(low, "scheduling remote command request"):
		// The quoted request names heartbeats and elections that have not happened yet.
		return nil
	case strings.Contains(low, "shutting down the global connection pool") || strings.Contains(low, "shutting down the connection pool"):
		return nil
	case ctx.Process == "mongos" && strings.HasPrefix(low, "mongos version v"):
		et, cat, st, details = "PROCESS_START", types.CatNode, types.StatusSuccess, shorten(line, 200)
	case ctx.Process == "mongos" && strings.HasPrefix(low, "shutting down with code:"):
		et, cat, st, details = "PROCESS_SHUTDOWN", types.CatFailure, types.StatusWarn, shorten(line, 200)
	case strings.Contains(low, "new replica set config in use"):
		et, cat, st, details = "RS_CONFIG", types.CatTopology, types.StatusInfo, shorten(line, 220)
	case reTextPeerState.MatchString(msg):
		m := reTextPeerState.FindStringSubmatch(msg)
		et, cat, st, details = peerState(m[1], m[2])
	case strings.Contains(low, "mongodb starting"):
		et, cat, st, details = "PROCESS_START", types.CatNode, types.StatusSuccess, shorten(line, 200)
	case strings.Contains(low, "waiting for connections"):
		et, cat, st, details = "NODE_LISTEN", types.CatNode, types.StatusInfo, shorten(line, 200)
	case strings.Contains(low, "replica set config:"):
		et, cat, st, details = "RS_CONFIG", types.CatTopology, types.StatusInfo, shorten(line, 220)
	case reMemberStateLine.MatchString(line):
		m := reMemberStateLine.FindStringSubmatch(line)
		if len(m) > 1 {
			et, cat, st, details = "MEMBER_STATE", types.CatRole, types.StatusInfo, "state="+m[1]
		} else {
			et, cat, st, details = "MEMBER_STATE", types.CatRole, types.StatusInfo, shorten(line, 200)
		}
	case reTextOwnState.MatchString(msg) && !strings.Contains(low, "transition to primary") && !strings.Contains(low, "transition to secondary"):
		m := reTextOwnState.FindStringSubmatch(msg)
		et, cat, st, details = "MEMBER_STATE", types.CatRole, types.StatusInfo, "newState="+strings.ToUpper(m[1])+" oldState="+strings.ToUpper(m[2])
	case reTextOwnState.MatchString(msg) && strings.Contains(low, "transition to secondary"):
		et, cat, st, details = "SECONDARY_TRANSITION", types.CatRole, types.StatusInfo, shorten(line, 200)
	case strings.Contains(low, "transition to primary"):
		et, cat, st, details = "PRIMARY_TRANSITION", types.CatRole, types.StatusSuccess, shorten(line, 200)
	case isStepDown(low, ctx):
		et, cat, st, details = "STEPDOWN", types.CatRole, types.StatusWarn, shorten(line, 200)
	case isElectionLost(low):
		et, cat, st, details = "ELECTION_FAIL", types.CatRole, types.StatusFailure, shorten(line, 200)
	case strings.Contains(low, "not running for primary") || strings.Contains(low, "not becoming primary"):
		et, cat, st, details = "ELECTION", types.CatRole, types.StatusInfo, shorten(line, 200)
	case strings.Contains(low, "dry election"):
		et, cat, st, details = "ELECTION", types.CatRole, types.StatusInfo, shorten(line, 200)
	case replLine && !textHasElectionNoise(low) && strings.Contains(low, "election") && strings.Contains(low, "succeed"):
		et, cat, st, details = "ELECTION_SUCCESS", types.CatRole, types.StatusSuccess, shorten(line, 200)
	case replLine && !textHasElectionNoise(low) && strings.Contains(low, "election") && (strings.Contains(low, "fail") || strings.Contains(low, "abort")):
		et, cat, st, details = "ELECTION_FAIL", types.CatRole, types.StatusFailure, shorten(line, 200)
	case replLine && textMentionsRealElection(low):
		et, cat, st, details = "ELECTION", types.CatRole, types.StatusInfo, shorten(line, 200)
	case replLine && isRollback(low):
		et, cat, st, details = "ROLLBACK", types.CatReplication, rollbackStatus(low), shorten(line, 200)
	case strings.Contains(low, "initial sync"):
		et, cat, st, details = "INITIAL_SYNC", types.CatReplication, initialSyncStatus(low), shorten(line, 200)
	case strings.Contains(low, "heartbeat") && (strings.Contains(low, "fail") || strings.Contains(low, "timeout")):
		et, cat, st, details = "HEARTBEAT_FAIL", types.CatTopology, types.StatusFailure, shorten(line, 200)
	case strings.Contains(low, "heartbeat"):
		et, cat, st, details = "HEARTBEAT", types.CatTopology, types.StatusInfo, shorten(line, 200)
	case strings.Contains(low, "replsetinitiate") || strings.Contains(low, "initiating a replica set"):
		et, cat, st, details = "RS_INITIATE", types.CatTopology, types.StatusSuccess, shorten(line, 200)
	case strings.Contains(low, "reconfig"):
		et, cat, st, details = "RECONFIG", types.CatTopology, types.StatusInfo, shorten(line, 200)
	case strings.Contains(low, "chunk") && strings.Contains(low, "move"):
		et, cat, st, details = "CHUNK_MIGRATION", types.CatSharding, types.StatusInfo, shorten(line, 200)
	case strings.Contains(low, "balancer"):
		et, cat, st, details = "BALANCER", types.CatSharding, types.StatusInfo, shorten(line, 200)
	case strings.Contains(low, "authentication failed"):
		et, cat, st, details = "AUTH_FAILURE", types.CatFailure, types.StatusFailure, shorten(line, 200)
	case strings.Contains(low, "connection reset") || strings.Contains(low, "network error"):
		et, cat, st, details = "NETWORK_ERROR", types.CatFailure, types.StatusFailure, shorten(line, 200)
	case isProcessShutdown(low):
		et, cat, st, details = "PROCESS_SHUTDOWN", types.CatFailure, types.StatusWarn, shorten(line, 200)
	case strings.Contains(low, "fatal") || strings.Contains(low, "assertion"):
		et, cat, st, details = "FATAL_ERROR", types.CatFailure, types.StatusFailure, shorten(line, 200)
	case strings.Contains(low, "slow query"):
		et, cat, st, details = "SLOW_QUERY", types.CatPerformance, types.StatusWarn, shorten(line, 200)
	case strings.Contains(low, "changed sync source"):
		et, cat, st, details = "SYNC_SOURCE_CHANGE", types.CatReplication, types.StatusInfo, shorten(line, 200)
	case strings.Contains(low, "oplog window"):
		et, cat, st, details = "OPLOG_WINDOW", types.CatReplication, types.StatusWarn, shorten(line, 200)
	case isQuorumLoss(low):
		et, cat, st, details = "QUORUM_LOSS", types.CatTopology, types.StatusFailure, shorten(line, 200)
	case strings.Contains(low, "quorum check") && strings.Contains(low, "succeeded"):
		et, cat, st, details = "QUORUM_OK", types.CatTopology, types.StatusSuccess, shorten(line, 200)
	case strings.Contains(low, "not reachable"):
		et, cat, st, details = "MEMBER_UNREACHABLE", types.CatTopology, types.StatusFailure, shorten(line, 200)
	case strings.Contains(low, "connection pool"):
		et, cat, st, details = "CONN_POOL_ERROR", types.CatFailure, types.StatusFailure, shorten(line, 200)
	case strings.Contains(low, "socket exception") || strings.Contains(low, "socketexception"):
		et, cat, st, details = "SOCKET_ERROR", types.CatFailure, types.StatusFailure, shorten(line, 200)
	case strings.Contains(low, "dns resolution") || strings.Contains(low, "dns lookup"):
		et, cat, st, details = "DNS_ERROR", types.CatFailure, types.StatusFailure, shorten(line, 200)
	case strings.Contains(low, "write concern") || strings.Contains(low, "writeconcernerror"):
		et, cat, st, details = "WRITE_CONCERN_ERROR", types.CatFailure, types.StatusFailure, shorten(line, 200)
	case strings.Contains(low, "migration started"):
		et, cat, st, details = "CHUNK_MIGRATION", types.CatSharding, types.StatusInfo, "phase=start "+shorten(line, 180)
	case strings.Contains(low, "migration committed"):
		et, cat, st, details = "CHUNK_MIGRATION", types.CatSharding, types.StatusSuccess, "phase=complete "+shorten(line, 180)
	case strings.Contains(low, "migration aborted"):
		et, cat, st, details = "CHUNK_MIGRATION", types.CatSharding, types.StatusFailure, "phase=abort "+shorten(line, 180)
	case strings.Contains(low, "index build") && strings.Contains(low, "starting"):
		et, cat, st, details = "INDEX_BUILD", types.CatPerformance, types.StatusInfo, "phase=start "+shorten(line, 180)
	case strings.Contains(low, "index build") && (strings.Contains(low, "completed") || strings.Contains(low, "done")):
		et, cat, st, details = "INDEX_BUILD", types.CatPerformance, types.StatusSuccess, "phase=complete "+shorten(line, 180)
	case strings.Contains(low, "exceeded time limit") || strings.Contains(low, "maxtimemsexpired"):
		et, cat, st, details = "OP_TIMEOUT", types.CatPerformance, types.StatusFailure, shorten(line, 200)
	case strings.Contains(low, "cursor") && strings.Contains(low, "timed out"):
		et, cat, st, details = "CURSOR_TIMEOUT", types.CatPerformance, types.StatusWarn, shorten(line, 200)
	case strings.Contains(low, "applying batch of operations from oplog"):
		et, cat, st, details = "REPL_OPLOG", types.CatReplication, types.StatusInfo, shorten(line, 200)
	case isOplogReplicationLine(low) && reSlowMS.MatchString(line):
		et, cat, st, details = "OPLOG_TAIL_SLOW", types.CatReplication, types.StatusWarn, shorten(line, 200)
	case reSlowMS.MatchString(line):
		et, cat, st, details = "LONG_RUNNING_CMD", types.CatPerformance, types.StatusWarn, shorten(line, 200)
	case strings.Contains(low, "secondary") && strings.Contains(low, "transition"):
		et, cat, st, details = "SECONDARY_TRANSITION", types.CatRole, types.StatusInfo, shorten(line, 200)
	default:
		return nil
	}
	return finalizeEvent(path, line, ctx, ts, et, cat, st, details)
}

// classifyTextData handles legacy lines whose message quotes user data. Only the
// operation itself is an event: slow operations, index builds, and errors.
func classifyTextData(line, low string) (string, types.EventCategory, types.EventStatus, string) {
	switch {
	case strings.Contains(low, "index build") && internalIndexText(low):
		return "", "", types.StatusUnknown, ""
	case strings.Contains(low, "index build") && strings.Contains(low, "starting"):
		return "INDEX_BUILD", types.CatPerformance, types.StatusInfo, "phase=start " + shorten(line, 180)
	case strings.Contains(low, "index build") && (strings.Contains(low, "completed") || strings.Contains(low, "done")):
		return "INDEX_BUILD", types.CatPerformance, types.StatusSuccess, "phase=complete " + shorten(line, 180)
	case strings.Contains(low, "exceeded time limit") || strings.Contains(low, "maxtimemsexpired"):
		return "OP_TIMEOUT", types.CatPerformance, types.StatusFailure, shorten(line, 200)
	case strings.Contains(low, "writeconcernerror") || strings.Contains(low, "writeconcernfailed"):
		return "WRITE_CONCERN_ERROR", types.CatFailure, types.StatusFailure, shorten(line, 200)
	case strings.Contains(low, "slow query"):
		return "SLOW_QUERY", types.CatPerformance, types.StatusWarn, shorten(line, 200)
	case isOplogReplicationLine(low) && reSlowMS.MatchString(line):
		return "OPLOG_TAIL_SLOW", types.CatReplication, types.StatusWarn, shorten(line, 200)
	case reSlowMS.MatchString(line):
		return "LONG_RUNNING_CMD", types.CatPerformance, types.StatusWarn, shorten(line, 200)
	case strings.HasPrefix(low, "cursor") && strings.Contains(low, "timed out"):
		return "CURSOR_TIMEOUT", types.CatPerformance, types.StatusWarn, shorten(line, 200)
	case strings.Contains(low, "fatal assertion"):
		return "FATAL_ERROR", types.CatFailure, types.StatusFailure, shorten(line, 200)
	}
	return "", "", types.StatusUnknown, ""
}

func internalIndexText(low string) bool {
	for _, ns := range []string{" on ns local.", " on ns config.", " on ns admin.", " on: local.", " on: config.", " on: admin."} {
		if strings.Contains(low, ns) {
			return true
		}
	}
	return false
}

func finalizeEvent(path, raw string, ctx *ScanContext, ts time.Time, et string, cat types.EventCategory, st types.EventStatus, details string) *types.StructuredEvent {
	if ctx.RSName != "" && types.DetailField(details, "rs=") == "" {
		details = fmt.Sprintf("rs=%s %s", ctx.RSName, details)
	}
	if ctx.Version != "" && strings.HasPrefix(et, "PROCESS_START") {
		details = fmt.Sprintf("version=%s %s", ctx.Version, details)
	}
	if ctx.Process != "" && !strings.Contains(details, "process=") &&
		(cat == types.CatNode || strings.HasPrefix(et, "PROCESS_") || et == "NODE_LISTEN") {
		details = fmt.Sprintf("process=%s %s", ctx.Process, strings.TrimSpace(details))
	}
	ctx.noteState(et, details)
	return &types.StructuredEvent{
		Tentative:  et == "STEPDOWN" && isStepDownLine(raw),
		Time:       ts,
		Node:       ctx.NodeLabel(),
		HostPort:   ctx.HostPort(),
		EventType:  et,
		Status:     st,
		Details:    strings.TrimSpace(details),
		Category:   cat,
		SourceFile: stripControls(path),
		Raw:        stripControls(raw),
	}
}

func jsonAttrSummary(attr map[string]interface{}, msg string) string {
	if attr == nil {
		return msg
	}
	parts := []string{}
	for _, k := range []string{
		"term", "newState", "oldState", "from", "to", "syncSource",
		"member", "name", "error", "code", "replicaSetId",
		"namespace", "shard", "donorShard", "recipientShard",
		"indexName", "buildUUID", "hostAndPort", "service", "ns",
		"durationMillis", "planSummary", "target",
	} {
		if v, ok := attr[k]; ok {
			parts = append(parts, fmt.Sprintf("%s=%s", k, attrText(v)))
		}
	}
	if len(parts) == 0 {
		return msg
	}
	return strings.Join(parts, " ")
}

func configSummary(attr map[string]interface{}, msg string) string {
	cfg, ok := attr["config"].(map[string]interface{})
	if !ok {
		return msg
	}
	members, _ := cfg["members"].([]interface{})
	return fmt.Sprintf("version=%s members=%d", attrText(cfg["version"]), len(members))
}

// replDetails keeps the message and adds the attributes, because the message of
// a generic replication line is the only thing that says what happened.
func replDetails(attr map[string]interface{}, msg string) string {
	summary := jsonAttrSummary(attr, msg)
	if summary == msg {
		return msg
	}
	return msg + " " + summary
}

func enrichMigrationDetails(ctx *ScanContext, attr map[string]interface{}, details string) string {
	ns := migrationNamespace(attr)
	id := migrationUUID(attr)
	if ns != "" {
		if ctx.LastMigrationNS != "" && ns != ctx.LastMigrationNS && id == "" {
			ctx.LastMigrationID = ""
		}
		ctx.LastMigrationNS = ns
		if !strings.Contains(details, "namespace=") {
			details += " namespace=" + ns
		}
	} else if ctx.LastMigrationNS != "" && !strings.Contains(details, "namespace=") {
		details += " namespace=" + ctx.LastMigrationNS
		ns = ctx.LastMigrationNS
	}
	if id != "" {
		ctx.LastMigrationID = id
		if !strings.Contains(details, "migrationId=") {
			details += " migrationId=" + id
		}
	} else if ctx.LastMigrationID != "" && !strings.Contains(details, "migrationId=") &&
		(ns == "" || ns == ctx.LastMigrationNS) {
		details += " migrationId=" + ctx.LastMigrationID
	}
	end := strings.Contains(details, "phase=complete") || strings.Contains(details, "phase=abort")
	if r := migrationRange(attr); r != "" {
		ctx.LastMigrationRange = r
	} else if end && len(ctx.EndedRanges) > 0 {
		ctx.LastMigrationRange = ctx.EndedRanges[0]
		ctx.EndedRanges = ctx.EndedRanges[1:]
	}
	if r := ctx.LastMigrationRange; r != "" && ns == ctx.LastMigrationNS &&
		(end || strings.Contains(details, "phase=start")) {
		details += " range=" + r
	}
	return details
}

func migrationRange(attr map[string]interface{}) string {
	if req, ok := attr["requestParameters"].(map[string]interface{}); ok {
		return chunkRange(req)
	}
	// MongoDB 4.4 and 5.0 write the request as text: "ns: db.coll, [min, max), ...".
	if req, ok := attr["requestParameters"].(string); ok {
		if m := reRequestRange.FindStringSubmatch(req); m != nil {
			return strings.ReplaceAll(m[1], " ", "")
		}
	}
	return chunkRange(attr)
}

// chunkRange returns the min and max of a chunk without spaces, as details are split at them.
func chunkRange(attr map[string]interface{}) string {
	for _, keys := range [][2]string{{"min", "max"}, {"chunkMin", "chunkMax"}} {
		low, okLow := attr[keys[0]].(map[string]interface{})
		high, okHigh := attr[keys[1]].(map[string]interface{})
		if !okLow || !okHigh {
			continue
		}
		from, errFrom := json.Marshal(low)
		to, errTo := json.Marshal(high)
		if errFrom == nil && errTo == nil {
			return strings.ReplaceAll("["+string(from)+","+string(to)+")", " ", `\u0020`)
		}
	}
	return ""
}

func migrationNamespace(attr map[string]interface{}) string {
	if attr == nil {
		return ""
	}
	if ns, ok := attr["namespace"].(string); ok && ns != "" {
		return ns
	}
	if ns, ok := attr["ns"].(string); ok && ns != "" {
		return ns
	}
	if req, ok := attr["requestParameters"].(map[string]interface{}); ok {
		for _, key := range []string{"_shardsvrMoveRange", "_shardsvrMoveChunk", "moveChunk"} {
			if ns, ok := req[key].(string); ok && ns != "" {
				return ns
			}
		}
	}
	// MongoDB 4.4 and 5.0 write the request as text: "ns: db.coll, [min, max), ...".
	if req, ok := attr["requestParameters"].(string); ok {
		if m := reRequestNS.FindStringSubmatch(req); len(m) > 1 {
			return m[1]
		}
	}
	if req, ok := attr["request"].(map[string]interface{}); ok {
		if ns, ok := req["splitChunk"].(string); ok && ns != "" {
			return ns
		}
	}
	return ""
}

func migrationUUID(attr map[string]interface{}) string {
	if attr == nil {
		return ""
	}
	raw, ok := attr["migrationId"]
	if !ok {
		return ""
	}
	switch v := raw.(type) {
	case string:
		return v
	case map[string]interface{}:
		if uuid, ok := v["uuid"].(map[string]interface{}); ok {
			if s, ok := uuid["$uuid"].(string); ok {
				return s
			}
		}
		if s, ok := v["$uuid"].(string); ok {
			return s
		}
	}
	return ""
}

func jsonLagSummary(attr map[string]interface{}, msg string) string {
	if attr == nil {
		return msg
	}
	parts := []string{}
	for _, k := range []string{"lag", "replicationLag", "member", "syncSource"} {
		if v, ok := attr[k]; ok {
			parts = append(parts, fmt.Sprintf("%s=%s", k, attrText(v)))
		}
	}
	if len(parts) == 0 {
		return msg
	}
	return strings.Join(parts, " ")
}

func isProcessShutdown(low string) bool {
	// One process stop produces many subsystem lines. "Now exiting" is the
	// single line that marks the process actually leaving.
	return strings.Contains(low, "now exiting")
}

func isRollback(low string) bool {
	if strings.Contains(low, "rollback id") || strings.Contains(low, "rollbackid") ||
		strings.Contains(low, "rollback.id") || strings.Contains(low, "system.rollback") ||
		strings.Contains(low, "rollback to stable") {
		return false
	}
	return strings.Contains(low, "rollback") || strings.Contains(low, "rolling back")
}

func initialSyncStatus(low string) types.EventStatus {
	// 4.2 text logs write these during a healthy sync: a statistics line that
	// contains "failedInitialSyncAttempts: 0", and the normal oplog fetcher stop.
	if strings.Contains(low, "initial sync attempt statistics") ||
		(strings.Contains(low, "finished fetching oplog during initial sync: callbackcanceled") &&
			strings.Contains(low, "oplog fetcher is shutting down")) {
		return types.StatusInfo
	}
	// The counter is part of the statistics, also when the sync succeeded.
	low = reFailedAttempts.ReplaceAllString(low, "")
	if strings.Contains(low, "fail") || strings.Contains(low, "error") {
		return types.StatusFailure
	}
	if strings.Contains(low, "initial sync done") || strings.Contains(low, "initial sync complete") || strings.Contains(low, "finished initial sync") {
		return types.StatusSuccess
	}
	return types.StatusInfo
}

// isMigrationFailure matches the records mongod writes when a chunk migration fails.
// None of them says "migration aborted" or "migration failed" in the message:
// the recipient logs "Error during migration", the donor logs "Error while doing
// moveChunk", and the coordinator records the outcome in attr.decision.
func isMigrationFailure(low string, attr map[string]interface{}) bool {
	if strings.Contains(low, "error during migration") || strings.Contains(low, "error while doing movechunk") {
		return true
	}
	decision, _ := attr["decision"].(string)
	return strings.Contains(low, "migrationcoordinator") && strings.EqualFold(decision, "aborted")
}

func migrationPhase(low string) (string, types.EventStatus, bool) {
	switch {
	case strings.Contains(low, "starting chunk migration") || strings.Contains(low, "starting receiving end of chunk migration") || strings.Contains(low, "migration started"):
		return "phase=start", types.StatusInfo, true
	case strings.Contains(low, "migration succeeded") || strings.Contains(low, "migration commit succeeded") || strings.Contains(low, "migration committed"):
		return "phase=complete", types.StatusSuccess, true
	case strings.Contains(low, "migration finished"):
		return "phase=progress", types.StatusInfo, true
	case strings.Contains(low, "unregistering donate"):
		return "phase=progress", types.StatusInfo, true
	case strings.Contains(low, "migration abort") || strings.Contains(low, "migration failed") || strings.Contains(low, "migration aborted"):
		return "phase=abort", types.StatusFailure, true
	case strings.Contains(low, "chunk migration") || strings.Contains(low, "migration"):
		return "phase=progress", types.StatusInfo, true
	}
	return "", types.StatusUnknown, false
}

func isShardingMessage(low string) bool {
	for _, word := range []string{"chunk", "migrat", "balancer", "shard", "movechunk", "config server"} {
		if strings.Contains(low, word) {
			return true
		}
	}
	return false
}

func internalIndexNS(attr map[string]interface{}) bool {
	if attr == nil {
		return false
	}
	ns, _ := attr["namespace"].(string)
	if ns == "" {
		ns, _ = attr["ns"].(string)
	}
	return strings.HasPrefix(ns, "config.") || strings.HasPrefix(ns, "local.") || strings.HasPrefix(ns, "admin.")
}

// attrText prints whole numbers in full. JSON numbers are floats in Go, which would
// show 1500000 as 1.5e+06.
func attrText(v interface{}) string {
	switch x := v.(type) {
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case map[string]interface{}:
		if text := errorText(x); text != "" {
			return text
		}
		return jsonText(x)
	case []interface{}:
		items := make([]string, len(x))
		for i, item := range x {
			if _, nested := item.([]interface{}); nested {
				items[i] = jsonText(item)
			} else {
				items[i] = attrText(item)
			}
		}
		return "[" + strings.Join(items, " ") + "]"
	}
	return fmt.Sprintf("%v", v)
}

func jsonText(v interface{}) string {
	var out strings.Builder
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return ""
	}
	return stripControls(strings.TrimSpace(out.String()))
}

// errorText formats a MongoDB error object as "HostUnreachable (6): message".
func errorText(m map[string]interface{}) string {
	errmsg, _ := m["errmsg"].(string)
	name, _ := m["codeName"].(string)
	if code, ok := m["code"].(float64); ok {
		name = strings.TrimSpace(fmt.Sprintf("%s (%.0f)", name, code))
	}
	if name == "" || errmsg == "" {
		return name + errmsg
	}
	return name + ": " + errmsg
}

func slowQuerySummary(attr map[string]interface{}, msg string) string {
	if attr == nil {
		return msg
	}
	parts := []string{}
	for _, k := range []string{"ns", "durationMillis", "planSummary"} {
		if v, ok := attr[k]; ok {
			parts = append(parts, fmt.Sprintf("%s=%s", k, attrText(v)))
		}
	}
	if len(parts) == 0 {
		return msg
	}
	return strings.Join(parts, " ")
}

func shorten(s string, n int) string {
	s = stripControls(strings.TrimSpace(s))
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func stripControls(s string) string { return utils.StripControls(s) }

func stripControlsInMap(m map[string]interface{}) {
	for k, v := range m {
		clean := stripControls(k)
		if clean != k {
			delete(m, k)
		}
		m[clean] = stripControlsInValue(v)
	}
}

func stripControlsInValue(v interface{}) interface{} {
	switch t := v.(type) {
	case string:
		return stripControls(t)
	case map[string]interface{}:
		stripControlsInMap(t)
	case []interface{}:
		for i := range t {
			t[i] = stripControlsInValue(t[i])
		}
	}
	return v
}
