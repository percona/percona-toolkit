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
	"testing"
	"time"

	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/types"
)

func TestCountInWindowIsTrailing(t *testing.T) {
	base := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)
	evts := []*types.StructuredEvent{
		{Time: base, EventType: "ELECTION_SUCCESS"},
		{Time: base.Add(4 * time.Minute), EventType: "ELECTION_SUCCESS"},
		{Time: base.Add(8 * time.Minute), EventType: "ELECTION_SUCCESS"},
	}
	n := countInWindow(evts, 1, func(e *types.StructuredEvent) bool {
		return e.EventType == "ELECTION_SUCCESS"
	}, 5*time.Minute)
	if n != 2 {
		t.Fatalf("trailing 5 minute count = %d, want 2", n)
	}
}

func TestSyncTimeoutRequiresDeadline(t *testing.T) {
	start := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)
	evts := []*types.StructuredEvent{
		{Time: start, Node: "n1", EventType: "INITIAL_SYNC", Status: types.StatusInfo},
		{Time: start.Add(time.Minute), Node: "n1", EventType: "NODE_LISTEN", Status: types.StatusInfo},
	}
	markSyncTimeout(evts, 0)
	if evts[0].Anomaly != "" {
		t.Fatalf("short log marked %q", evts[0].Anomaly)
	}
}

func TestMigrationMatchUsesNamespace(t *testing.T) {
	if sameMigration("phase=start namespace=db.a", "phase=complete namespace=db.b") {
		t.Fatal("different namespaces matched")
	}
	if !sameMigration("phase=start namespace=db.a", "phase=complete namespace=db.a") {
		t.Fatal("same namespace did not match")
	}
	if sameMigration("phase=start", "phase=complete namespace=db.a") {
		t.Fatal("missing namespace matched a named migration")
	}
	if !sameMigration("phase=start migrationId=abc", "phase=complete migrationId=abc") {
		t.Fatal("same migration id did not match")
	}
}

func sequence(evts ...*types.StructuredEvent) []*types.StructuredEvent {
	base := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)
	for i, e := range evts {
		e.Time = base.Add(time.Duration(i) * time.Second)
	}
	return evts
}

func TestChainKeepsOneSequenceID(t *testing.T) {
	ResetSequenceCounter()
	evts := sequence(
		&types.StructuredEvent{Node: "a", RSName: "rs0", EventType: "STEPDOWN"},
		&types.StructuredEvent{Node: "a", RSName: "rs0", EventType: "STEPDOWN"},
		&types.StructuredEvent{Node: "b", RSName: "rs0", EventType: "ELECTION_SUCCESS"},
		&types.StructuredEvent{Node: "b", RSName: "rs0", EventType: "PRIMARY_TRANSITION"},
	)
	Correlate(evts)
	for i, e := range evts {
		if e.SequenceID != "stepdown-1" {
			t.Errorf("event %d has sequence %q, want stepdown-1", i, e.SequenceID)
		}
	}

	ResetSequenceCounter()
	evts = sequence(
		&types.StructuredEvent{Node: "a", EventType: "INITIAL_SYNC", Status: types.StatusInfo},
		&types.StructuredEvent{Node: "a", EventType: "INITIAL_SYNC", Status: types.StatusInfo},
		&types.StructuredEvent{Node: "a", EventType: "INITIAL_SYNC", Status: types.StatusSuccess},
	)
	Correlate(evts)
	for i, e := range evts {
		if e.SequenceID != "isync-1" {
			t.Errorf("event %d has sequence %q, want isync-1", i, e.SequenceID)
		}
	}
}

func TestStepdownIsNotLinkedToAnotherSetOrNode(t *testing.T) {
	evts := sequence(
		&types.StructuredEvent{Node: "a", SourceFile: "a.log", EventType: "STEPDOWN"},
		&types.StructuredEvent{Node: "b", SourceFile: "b.log", EventType: "ELECTION_SUCCESS"},
	)
	Correlate(evts)
	if evts[0].SequenceID != "" || evts[1].Details != "" {
		t.Errorf("events of unknown replica sets were linked: %+v %+v", evts[0], evts[1])
	}
	evts = sequence(
		&types.StructuredEvent{Node: "a", RSName: "rs0", EventType: "STEPDOWN"},
		&types.StructuredEvent{Node: "b", RSName: "rs0", EventType: "ELECTION"},
		&types.StructuredEvent{Node: "c", RSName: "rs0", EventType: "PRIMARY_TRANSITION"},
	)
	Correlate(evts)
	if evts[2].SequenceID != "" {
		t.Error("a primary that did not run in the election was linked to it")
	}
}

func TestRestartOfAnotherPortIsNotLinked(t *testing.T) {
	evts := sequence(
		&types.StructuredEvent{Node: "box", HostPort: "box:27017", EventType: "PROCESS_SHUTDOWN"},
		&types.StructuredEvent{Node: "box", HostPort: "box:27018", EventType: "PROCESS_START"},
	)
	Correlate(evts)
	if evts[1].SequenceID != "" {
		t.Error("two processes on one host were linked as a restart")
	}
}

func TestAnomalyScope(t *testing.T) {
	hb := func(node, target string) *types.StructuredEvent {
		return &types.StructuredEvent{Node: node, EventType: "HEARTBEAT_FAIL", Details: "target=" + target}
	}
	evts := sequence(hb("a", "c"), hb("b", "c"), hb("a", "d"), hb("a", "c"), hb("a", "c"))
	MarkAnomalies(evts)
	for i, want := range []string{"", "", "", "", "SUSTAINED_HB_FAIL"} {
		if evts[i].Anomaly != want {
			t.Errorf("heartbeat %d: anomaly %q, want %q", i, evts[i].Anomaly, want)
		}
	}

	flags := []*types.StructuredEvent{{EventType: "SLOW_QUERY", Details: "ns=shop.featureflags"}}
	MarkAnomalies(flags)
	if flags[0].Anomaly != "" {
		t.Errorf("a namespace that contains lag was tagged %s", flags[0].Anomaly)
	}

	// Three crashes: only start lines, no shutdown line.
	start := func() *types.StructuredEvent {
		return &types.StructuredEvent{Node: "a", EventType: "PROCESS_START"}
	}
	evts = sequence(start(), start(), start(), start())
	MarkAnomalies(evts)
	if evts[2].Anomaly != "" || evts[3].Anomaly != "NODE_FLAPPING" {
		t.Errorf("flapping tags = %q %q", evts[2].Anomaly, evts[3].Anomaly)
	}
}

func TestAnomalyLimits(t *testing.T) {
	auth := func(n int) []*types.StructuredEvent {
		var evts []*types.StructuredEvent
		for i := 0; i < n; i++ {
			evts = append(evts, &types.StructuredEvent{Node: "a", EventType: "AUTH_FAILURE"})
		}
		return sequence(evts...)
	}
	evts := auth(5)
	MarkAnomalies(evts)
	if evts[3].Anomaly != "" || evts[4].Anomaly != "AUTH_BURST" {
		t.Errorf("auth tags = %q %q", evts[3].Anomaly, evts[4].Anomaly)
	}

	lag := []*types.StructuredEvent{
		{EventType: "REPL_LAG", Details: "lag=10"},
		{EventType: "REPL_LAG", Details: "replicationLag=600"},
	}
	MarkAnomalies(lag)
	if lag[0].Anomaly != "LAG" || lag[1].Anomaly != "LAG,LAG_SPIKE" {
		t.Errorf("lag tags = %q %q", lag[0].Anomaly, lag[1].Anomaly)
	}

	start := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)
	stalled := []*types.StructuredEvent{
		{Time: start, Node: "a", EventType: "INITIAL_SYNC", Status: types.StatusInfo},
		{Time: start.Add(121 * time.Minute), Node: "a", EventType: "NODE_LISTEN", Status: types.StatusInfo},
	}
	MarkAnomalies(stalled)
	if stalled[0].Anomaly != "SYNC_TIMEOUT" {
		t.Errorf("stalled sync tag = %q", stalled[0].Anomaly)
	}
}

func TestTakeoverLinksTheRightPrimary(t *testing.T) {
	evts := sequence(
		&types.StructuredEvent{Node: "n0", RSName: "rs0", EventType: "ELECTION_SUCCESS"},
		&types.StructuredEvent{Node: "n2", RSName: "rs0", EventType: "STEPDOWN"},
		&types.StructuredEvent{Node: "n0", RSName: "rs0", EventType: "PRIMARY_TRANSITION"},
		&types.StructuredEvent{Node: "n1", RSName: "rs0", EventType: "ELECTION_SUCCESS"},
		&types.StructuredEvent{Node: "n1", RSName: "rs0", EventType: "PRIMARY_TRANSITION"},
	)
	Correlate(evts)
	if evts[1].SequenceID == "" || evts[2].SequenceID != evts[1].SequenceID {
		t.Errorf("step down %q is not linked to its primary %q", evts[1].SequenceID, evts[2].SequenceID)
	}
	if evts[4].SequenceID == evts[1].SequenceID {
		t.Error("step down is linked to a later primary")
	}
}

func TestReplicaSetNameMustStartAWord(t *testing.T) {
	evts := sequence(
		&types.StructuredEvent{Node: "a", SourceFile: "a.log", EventType: "HEARTBEAT_FAIL", Details: "errors=3"},
		&types.StructuredEvent{Node: "b", SourceFile: "b.log", EventType: "ELECTION", Details: "members=3"},
	)
	Correlate(evts)
	if evts[0].SequenceID != "" || evts[1].SequenceID != "" {
		t.Errorf("unrelated events were linked: %q %q", evts[0].SequenceID, evts[1].SequenceID)
	}
}

func TestMigrationWaitEndsAtTheNextStart(t *testing.T) {
	mig := func(node, phase string) *types.StructuredEvent {
		return &types.StructuredEvent{Node: node, EventType: "CHUNK_MIGRATION", Details: "phase=" + phase + " namespace=db.a"}
	}
	// The end of the first migration is missing. The other shard does not matter.
	evts := sequence(mig("a", "start"), mig("a", "start"), mig("b", "start"), mig("a", "complete"), mig("b", "complete"))
	Correlate(evts)
	if evts[0].SequenceID != "" {
		t.Error("the first start was linked to the end of another migration")
	}
	if evts[1].SequenceID == "" || evts[1].SequenceID != evts[3].SequenceID {
		t.Errorf("start %q and end %q are not linked", evts[1].SequenceID, evts[3].SequenceID)
	}
	if evts[2].SequenceID == "" || evts[2].SequenceID != evts[4].SequenceID {
		t.Errorf("other shard: start %q and end %q are not linked", evts[2].SequenceID, evts[4].SequenceID)
	}
}

func TestPrimaryBelongsToTheSecondStepDown(t *testing.T) {
	ev := func(node, eventType string) *types.StructuredEvent {
		return &types.StructuredEvent{Node: node, RSName: "rs0", EventType: eventType}
	}
	evts := sequence(ev("a", "STEPDOWN"), ev("b", "ELECTION_FAIL"), ev("a", "STEPDOWN"), ev("b", "ELECTION_SUCCESS"), ev("b", "PRIMARY_TRANSITION"))
	Correlate(evts)
	for _, msg := range []string{"Not becoming primary, we have been superseded already", "Not running for primary, election has been cancelled"} {
		gaveUp := ev("b", "ELECTION")
		gaveUp.Details = msg
		evts := sequence(ev("a", "STEPDOWN"), ev("b", "ELECTION"), gaveUp, ev("a", "STEPDOWN"), ev("b", "ELECTION_SUCCESS"), ev("b", "PRIMARY_TRANSITION"))
		Correlate(evts)
		if evts[5].SequenceID != evts[3].SequenceID {
			t.Errorf("%s: the primary is in chain %q, want %q", msg, evts[5].SequenceID, evts[3].SequenceID)
		}
	}
	retry := func() {
		// The candidate tries again before the second step down.
		evts := sequence(ev("a", "STEPDOWN"), ev("b", "ELECTION_FAIL"), ev("b", "ELECTION"), ev("a", "STEPDOWN"), ev("b", "ELECTION_SUCCESS"), ev("b", "PRIMARY_TRANSITION"))
		Correlate(evts)
		if evts[5].SequenceID != evts[3].SequenceID || evts[5].SequenceID == evts[0].SequenceID {
			t.Errorf("retry: the primary is in chain %q, want %q", evts[5].SequenceID, evts[3].SequenceID)
		}
	}
	retry()
	if evts[0].SequenceID != evts[1].SequenceID || evts[0].SequenceID == evts[2].SequenceID {
		t.Errorf("step downs share a chain: %q %q %q", evts[0].SequenceID, evts[1].SequenceID, evts[2].SequenceID)
	}
	if evts[2].SequenceID != evts[3].SequenceID || evts[2].SequenceID != evts[4].SequenceID {
		t.Errorf("second chain is split: %q %q %q", evts[2].SequenceID, evts[3].SequenceID, evts[4].SequenceID)
	}
}

func TestStepDownChainEndsWithItsWinner(t *testing.T) {
	ev := func(node, eventType string) *types.StructuredEvent {
		return &types.StructuredEvent{Node: node, RSName: "rs0", EventType: eventType}
	}
	// b wins, then steps down before it is ready. The later primary is not part of the first chain.
	evts := sequence(ev("a", "STEPDOWN"), ev("b", "ELECTION"), ev("b", "ELECTION_SUCCESS"), ev("b", "STEPDOWN"), ev("b", "ELECTION"), ev("b", "ELECTION_SUCCESS"), ev("b", "PRIMARY_TRANSITION"))
	Correlate(evts)
	if evts[6].SequenceID != evts[3].SequenceID || evts[6].SequenceID == evts[0].SequenceID {
		t.Errorf("second step down: the primary is in chain %q, want %q", evts[6].SequenceID, evts[3].SequenceID)
	}

	// One step down written as two lines, and another candidate that gives up after b won.
	rival := ev("c", "ELECTION")
	rival.Details = "Not running for primary, we have been superseded already"
	evts = sequence(ev("b", "ELECTION"), ev("b", "ELECTION_SUCCESS"), ev("a", "STEPDOWN"), rival, ev("a", "STEPDOWN"), ev("b", "PRIMARY_TRANSITION"))
	Correlate(evts)
	if evts[5].SequenceID != evts[2].SequenceID {
		t.Errorf("one step down in two lines: the primary is in chain %q, want %q", evts[5].SequenceID, evts[2].SequenceID)
	}
}
