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

package correlator

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/types"
)

var seqCounter int

func nextSeqID(prefix string) string {
	seqCounter++
	return fmt.Sprintf("%s-%d", prefix, seqCounter)
}

// ResetSequenceCounter resets the internal counter (useful for tests).
func ResetSequenceCounter() { seqCounter = 0 }

// link puts two events in the same sequence. An event that already belongs to one
// keeps its ID, so a longer chain is not split when a later step matches again.
func link(prefix string, a, b *types.StructuredEvent) {
	switch {
	case a.SequenceID == "" && b.SequenceID == "":
		a.SequenceID = nextSeqID(prefix)
		b.SequenceID = a.SequenceID
	case a.SequenceID == "":
		a.SequenceID = b.SequenceID
	case b.SequenceID == "":
		b.SequenceID = a.SequenceID
	}
}

// sameNode compares servers, not host names: two mongod processes can share a host,
// and files without a startup line can share a short label.
func sameNode(a, b *types.StructuredEvent) bool {
	if a.HostPort != "" && b.HostPort != "" {
		return a.HostPort == b.HostPort
	}
	return a.Node == b.Node
}

func nodeKey(e *types.StructuredEvent) string {
	if e.HostPort != "" {
		return e.HostPort
	}
	return e.Node
}

// addSeqTag prepends a "sequence=..." hint to an event's details, but only once.
// Without this guard an event matched by two upstream events (e.g. an election
// preceded by two stepdown lines) would receive the same tag repeatedly.
func addSeqTag(details, tag string) string {
	if strings.Contains(details, tag) {
		return details
	}
	return strings.TrimSpace(tag + " " + details)
}

// SortByTime sorts events chronologically (stable for equal timestamps).
func SortByTime(evts []*types.StructuredEvent) {
	sort.SliceStable(evts, func(i, j int) bool {
		if evts[i].Time.Equal(evts[j].Time) {
			return evts[i].SourceFile < evts[j].SourceFile
		}
		return evts[i].Time.Before(evts[j].Time)
	})
}

// Correlate adds cross-node sequence hints to event details and assigns SequenceIDs.
func Correlate(evts []*types.StructuredEvent) {
	correlateHeartbeatElection(evts)
	correlateStepdownChain(evts)
	correlateSyncLifecycle(evts)
	correlateMigrationLifecycle(evts)
	correlateRestartSequence(evts)
	correlateRollbackCascade(evts)
}

func correlateHeartbeatElection(evts []*types.StructuredEvent) {
	for i := range evts {
		if evts[i].EventType != "HEARTBEAT_FAIL" {
			continue
		}
		t0 := evts[i].Time
		for j := i + 1; j < len(evts); j++ {
			if evts[j].Time.Sub(t0) > 3*time.Minute {
				break
			}
			if !sameReplicaSet(evts[i], evts[j]) {
				continue
			}
			if strings.HasPrefix(evts[j].EventType, "ELECTION") {
				link("hb-elect", evts[i], evts[j])
				evts[j].Details = addSeqTag(evts[j].Details, "sequence=heartbeat_loss->election")
				break
			}
			if evts[j].EventType == "PRIMARY_TRANSITION" {
				link("hb-primary", evts[i], evts[j])
				evts[j].Details = addSeqTag(evts[j].Details, "sequence=heartbeat_loss->primary_change")
				break
			}
		}
	}
}

// reGaveUp matches the lines of a candidate that lost or stopped, such as "Not becoming
// primary, we have been superseded already".
var reGaveUp = regexp.MustCompile(`(?i)not (?:becoming|running for) primary`)

// correlateStepdownChain: STEPDOWN -> ELECTION -> PRIMARY_TRANSITION within 30s
func correlateStepdownChain(evts []*types.StructuredEvent) {
	gaveUp := make([]bool, len(evts))
	for i, e := range evts {
		gaveUp[i] = e.EventType == "ELECTION_FAIL" || e.EventType == "ELECTION" && reGaveUp.MatchString(e.Details)
	}
	for i := range evts {
		if evts[i].EventType != "STEPDOWN" {
			continue
		}
		t0 := evts[i].Time
		// Nodes that ran in this election. On a takeover the new primary wins the vote
		// just before the old one steps down.
		candidates := map[string]bool{}
		won := false
		for j := i - 1; j >= 0 && t0.Sub(evts[j].Time) <= 5*time.Second; j-- {
			if evts[j].EventType == "PRIMARY_TRANSITION" && sameReplicaSet(evts[i], evts[j]) {
				break
			}
			if strings.HasPrefix(evts[j].EventType, "ELECTION") && sameReplicaSet(evts[i], evts[j]) {
				candidates[nodeKey(evts[j])] = true
				won = won || evts[j].EventType == "ELECTION_SUCCESS"
			}
		}
		tagged, lost := false, false
		for j := i + 1; j < len(evts); j++ {
			if evts[j].Time.Sub(t0) > 30*time.Second {
				break
			}
			if !sameReplicaSet(evts[i], evts[j]) {
				continue
			}
			// Another node can only step down after it won, and after a lost election nobody
			// did. In both cases the next primary belongs to the second step down.
			if evts[j].EventType == "STEPDOWN" && (lost || !sameNode(evts[i], evts[j])) {
				break
			}
			if strings.HasPrefix(evts[j].EventType, "ELECTION") {
				switch {
				case evts[j].EventType == "ELECTION_SUCCESS":
					won, lost = true, false
				case gaveUp[j]:
					lost = !won // the lines of a retry do not change this
				}
				if !tagged {
					tagged = true
					link("stepdown", evts[i], evts[j])
					evts[j].Details = addSeqTag(evts[j].Details, "sequence=stepdown->election")
				}
				candidates[nodeKey(evts[j])] = true
			}
			if evts[j].EventType == "PRIMARY_TRANSITION" {
				if !candidates[nodeKey(evts[j])] {
					break // a later primary belongs to another step down
				}
				link("stepdown", evts[i], evts[j])
				evts[j].Details = addSeqTag(evts[j].Details, "sequence=stepdown->election->primary")
				break
			}
		}
	}
}

// correlateSyncLifecycle: INITIAL_SYNC start -> complete/fail on same node
func correlateSyncLifecycle(evts []*types.StructuredEvent) {
	for i := range evts {
		if evts[i].EventType != "INITIAL_SYNC" || evts[i].Status != types.StatusInfo {
			continue
		}
		t0 := evts[i].Time
		for j := i + 1; j < len(evts); j++ {
			if evts[j].Time.Sub(t0) > 2*time.Hour {
				break
			}
			if evts[j].EventType == "INITIAL_SYNC" && sameNode(evts[i], evts[j]) &&
				(evts[j].Status == types.StatusSuccess || evts[j].Status == types.StatusFailure) {
				link("isync", evts[i], evts[j])
				tag := "sequence=initial_sync_lifecycle"
				evts[i].Details = addSeqTag(evts[i].Details, tag)
				evts[j].Details = addSeqTag(evts[j].Details, tag)
				break
			}
		}
	}
}

// correlateMigrationLifecycle: CHUNK_MIGRATION start -> complete/fail. After a new start on
// the node, only an end with the same id or chunk range belongs to the previous one.
func correlateMigrationLifecycle(evts []*types.StructuredEvent) {
	for i := range evts {
		if evts[i].EventType != "CHUNK_MIGRATION" || !strings.Contains(evts[i].Details, "phase=start") {
			continue
		}
		t0 := evts[i].Time
		newStart := false
		for j := i + 1; j < len(evts); j++ {
			if evts[j].Time.Sub(t0) > 30*time.Minute {
				break
			}
			if evts[j].EventType != "CHUNK_MIGRATION" || !sameNode(evts[i], evts[j]) {
				continue
			}
			if strings.Contains(evts[j].Details, "phase=start") {
				if sameMigration(evts[i].Details, evts[j].Details) {
					break
				}
				newStart = true
				continue
			}
			if newStart && !sameIDOrRange(evts[i].Details, evts[j].Details) {
				continue
			}
			if evts[j].SequenceID == "" &&
				(strings.Contains(evts[j].Details, "phase=complete") || strings.Contains(evts[j].Details, "phase=abort")) &&
				sameMigration(evts[i].Details, evts[j].Details) {
				sid := nextSeqID("migrate")
				evts[i].SequenceID = sid
				evts[j].SequenceID = sid
				break
			}
		}
	}
}

// correlateRestartSequence: PROCESS_SHUTDOWN -> PROCESS_START on same node
func correlateRestartSequence(evts []*types.StructuredEvent) {
	for i := range evts {
		if evts[i].EventType != "PROCESS_SHUTDOWN" {
			continue
		}
		t0 := evts[i].Time
		for j := i + 1; j < len(evts); j++ {
			if evts[j].Time.Sub(t0) > 10*time.Minute {
				break
			}
			if evts[j].EventType == "PROCESS_START" && sameNode(evts[i], evts[j]) {
				link("restart", evts[i], evts[j])
				evts[j].Details = addSeqTag(evts[j].Details, "sequence=restart")
				break
			}
		}
	}
}

// correlateRollbackCascade: ROLLBACK -> INITIAL_SYNC or catch-up replication on same node
func correlateRollbackCascade(evts []*types.StructuredEvent) {
	for i := range evts {
		if evts[i].EventType != "ROLLBACK" {
			continue
		}
		t0 := evts[i].Time
		for j := i + 1; j < len(evts); j++ {
			if evts[j].Time.Sub(t0) > 10*time.Minute {
				break
			}
			if sameNode(evts[i], evts[j]) &&
				(evts[j].EventType == "INITIAL_SYNC" || evts[j].EventType == "REPL_OPLOG") {
				link("rollback", evts[i], evts[j])
				evts[j].Details = addSeqTag(evts[j].Details, "sequence=rollback->recovery")
				break
			}
		}
	}
}

// MarkAnomalies sets the Anomaly field using heuristic rules.
func MarkAnomalies(evts []*types.StructuredEvent) {
	for i := range evts {
		markRollback(evts, i)
		markLag(evts, i)
		markElectionStorm(evts, i)
		markFrequentElections(evts, i)
		markTopologyFlap(evts, i)
		markNodeFlapping(evts, i)
		markSyncFailure(evts, i)
		markAuthBurst(evts, i)
		markSustainedHeartbeatFail(evts, i)
		markSyncTimeout(evts, i)
	}
}

func markRollback(evts []*types.StructuredEvent, i int) {
	if evts[i].EventType == "ROLLBACK" {
		evts[i].Anomaly = appendTag(evts[i].Anomaly, "ROLLBACK")
	}
}

var reLagNum = regexp.MustCompile(`(?i)lag=([0-9]+(?:\.[0-9]+)?)`)

func markLag(evts []*types.StructuredEvent, i int) {
	if evts[i].EventType == "REPL_LAG" {
		evts[i].Anomaly = appendTag(evts[i].Anomaly, "LAG")
		if m := reLagNum.FindStringSubmatch(evts[i].Details); len(m) > 1 {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil && v > 10 {
				evts[i].Anomaly = appendTag(evts[i].Anomaly, "LAG_SPIKE")
			}
		}
	}
}

// 3+ elections in 5 minutes
func markElectionStorm(evts []*types.StructuredEvent, i int) {
	if !countsAsElection(evts[i]) {
		return
	}
	n := countInWindow(evts, i, func(e *types.StructuredEvent) bool {
		return countsAsElection(e) && sameReplicaSet(evts[i], e)
	}, 5*time.Minute)
	if n >= 3 {
		evts[i].Anomaly = appendTag(evts[i].Anomaly, "ELECTION_STORM")
	}
}

// 4+ elections in 15 minutes (original rule preserved)
func markFrequentElections(evts []*types.StructuredEvent, i int) {
	if !countsAsElection(evts[i]) {
		return
	}
	n := countInWindow(evts, i, func(e *types.StructuredEvent) bool {
		return countsAsElection(e) && sameReplicaSet(evts[i], e)
	}, 15*time.Minute)
	if n >= 4 {
		evts[i].Anomaly = appendTag(evts[i].Anomaly, "FREQUENT_ELECTIONS")
	}
}

func markTopologyFlap(evts []*types.StructuredEvent, i int) {
	if evts[i].EventType != "MEMBER_LEAVE" && evts[i].EventType != "MEMBER_JOIN" {
		return
	}
	n := countInWindow(evts, i, func(e *types.StructuredEvent) bool {
		return e.EventType == "MEMBER_LEAVE" || e.EventType == "MEMBER_JOIN"
	}, 30*time.Minute)
	if n >= 5 {
		evts[i].Anomaly = appendTag(evts[i].Anomaly, "TOPOLOGY_FLAP")
	}
}

// 3+ restarts of one node in 30 minutes. A crash writes no shutdown line, so a start
// that follows an earlier start counts as a restart too.
func markNodeFlapping(evts []*types.StructuredEvent, i int) {
	if evts[i].EventType != "PROCESS_START" {
		return
	}
	restarts := 0
	seenBefore := false
	for j := 0; j <= i; j++ {
		if evts[i].Time.Sub(evts[j].Time) > 30*time.Minute || !sameNode(evts[i], evts[j]) {
			continue
		}
		switch evts[j].EventType {
		case "PROCESS_START":
			if seenBefore {
				restarts++
			}
			seenBefore = true
		case "PROCESS_SHUTDOWN":
			seenBefore = true
		}
	}
	if restarts >= 3 {
		evts[i].Anomaly = appendTag(evts[i].Anomaly, "NODE_FLAPPING")
	}
}

func markSyncFailure(evts []*types.StructuredEvent, i int) {
	if evts[i].Status == types.StatusFailure && strings.Contains(evts[i].EventType, "SYNC") {
		evts[i].Anomaly = appendTag(evts[i].Anomaly, "SYNC_FAILURE")
	}
}

// 5+ AUTH_FAILURE from same node within 1 minute
func markAuthBurst(evts []*types.StructuredEvent, i int) {
	if evts[i].EventType != "AUTH_FAILURE" {
		return
	}
	n := countInWindow(evts, i, func(e *types.StructuredEvent) bool {
		return e.EventType == "AUTH_FAILURE" && sameNode(evts[i], e)
	}, 1*time.Minute)
	if n >= 5 {
		evts[i].Anomaly = appendTag(evts[i].Anomaly, "AUTH_BURST")
	}
}

var reHeartbeatTarget = regexp.MustCompile(`(?i)(?:target=|Heartbeat to )([^\s,]+)`)

func heartbeatTarget(e *types.StructuredEvent) string {
	if m := reHeartbeatTarget.FindStringSubmatch(e.Details); len(m) > 1 {
		return m[1]
	}
	return ""
}

// 3+ HEARTBEAT_FAIL within 30 seconds from one node to the same member
func markSustainedHeartbeatFail(evts []*types.StructuredEvent, i int) {
	if evts[i].EventType != "HEARTBEAT_FAIL" {
		return
	}
	n := countInWindow(evts, i, func(e *types.StructuredEvent) bool {
		return e.EventType == "HEARTBEAT_FAIL" && sameNode(evts[i], e) && heartbeatTarget(evts[i]) == heartbeatTarget(e)
	}, 30*time.Second)
	if n >= 3 {
		evts[i].Anomaly = appendTag(evts[i].Anomaly, "SUSTAINED_HB_FAIL")
	}
}

// INITIAL_SYNC start without complete within 2 hours on same node
func markSyncTimeout(evts []*types.StructuredEvent, i int) {
	if evts[i].EventType != "INITIAL_SYNC" || evts[i].Status != types.StatusInfo {
		return
	}
	t0 := evts[i].Time
	for j := i + 1; j < len(evts); j++ {
		if evts[j].Time.Sub(t0) > 2*time.Hour {
			evts[i].Anomaly = appendTag(evts[i].Anomaly, "SYNC_TIMEOUT")
			return
		}
		if evts[j].EventType == "INITIAL_SYNC" && sameNode(evts[i], evts[j]) &&
			(evts[j].Status == types.StatusSuccess || evts[j].Status == types.StatusFailure) {
			return
		}
	}
	// End of the log is not evidence that two hours passed.
	if len(evts) > 0 && evts[len(evts)-1].Time.Sub(t0) >= 2*time.Hour {
		evts[i].Anomaly = appendTag(evts[i].Anomaly, "SYNC_TIMEOUT")
	}
}

// countInWindow counts matching events within a time window around the given index.
// Exploits the sorted order of evts to break early.
func countInWindow(evts []*types.StructuredEvent, idx int, pred func(*types.StructuredEvent) bool, win time.Duration) int {
	t0 := evts[idx].Time
	c := 0
	// Trailing window: events in (t0-win, t0]. A forward scan would double the window.
	for j := idx; j >= 0; j-- {
		if t0.Sub(evts[j].Time) > win {
			break
		}
		if pred(evts[j]) {
			c++
		}
	}
	return c
}

// countsAsElection counts a finished election once. Dry runs and the other
// lines of the same election do not each count as a separate election.
func countsAsElection(e *types.StructuredEvent) bool {
	return e.EventType == "ELECTION_SUCCESS"
}

// sameReplicaSet matches events across files only when both replica sets are known.
// Rotated logs often have no startup line, and guessing would link different shards.
func sameReplicaSet(a, b *types.StructuredEvent) bool {
	ra, rb := replicaSetOf(a), replicaSetOf(b)
	if ra == "" || rb == "" {
		return a.SourceFile == b.SourceFile
	}
	return ra == rb
}

func replicaSetOf(e *types.StructuredEvent) string {
	if e.RSName != "" {
		return e.RSName
	}
	return types.DetailField(e.Details, "rs=")
}

func sameMigration(a, b string) bool {
	ida, idb := types.DetailField(a, "migrationId="), types.DetailField(b, "migrationId=")
	if ida != "" && idb != "" {
		return ida == idb
	}
	na, nb := types.DetailField(a, "namespace="), types.DetailField(b, "namespace=")
	if na == "" || nb == "" {
		return false
	}
	return na == nb && !differentRange(a, b)
}

// differentRange compares only ranges of the same format. MongoDB 4.4 and 5.0 write the
// start as text, in which for example dates and large numbers look different from JSON.
func differentRange(a, b string) bool {
	ra, rb := types.DetailField(a, "range="), types.DetailField(b, "range=")
	return ra != "" && rb != "" && isJSONRange(ra) == isJSONRange(rb) && ra != rb
}

func isJSONRange(r string) bool { return strings.HasPrefix(r, `[{"`) }

var (
	jsonRangeValues = strings.NewReplacer(`\u0020`, "", `{"$minKey":1}`, "MinKey", `{"$maxKey":1}`, "MaxKey")
	jsonRangeKey    = regexp.MustCompile(`([{,])"([^"]+)":`)
	wholeNumber     = regexp.MustCompile(`:(-?[0-9]+)\.0([,}])`)
)

// textRange returns a range in the format of the text lines: [{k:MinKey},{k:100}).
func textRange(r string) string {
	if isJSONRange(r) {
		r = jsonRangeKey.ReplaceAllString(jsonRangeValues.Replace(r), "$1$2:")
	}
	return wholeNumber.ReplaceAllString(r, ":$1$2")
}

func sameIDOrRange(a, b string) bool {
	if id := types.DetailField(a, "migrationId="); id != "" && id == types.DetailField(b, "migrationId=") {
		return true
	}
	r := types.DetailField(a, "range=")
	return r != "" && textRange(r) == textRange(types.DetailField(b, "range="))
}

func appendTag(cur, tag string) string {
	if strings.Contains(cur, tag) {
		return cur
	}
	if cur == "" {
		return tag
	}
	return cur + "," + tag
}
