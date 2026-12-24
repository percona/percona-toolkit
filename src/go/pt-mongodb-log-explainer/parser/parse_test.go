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
	"strings"
	"testing"
)

func TestClassificationRejectsFalsePositives(t *testing.T) {
	ctx := &ScanContext{}
	cases := []struct {
		line string
		want string
	}{
		{`2024-06-01T12:00:00.000+0000 I REPL [init] Initialized the rollback ID`, ""},
		{`2024-06-01T12:00:00.000+0000 I CONTROL [init] Shutting down the storage engine`, ""},
		{`2024-06-01T12:00:00.000+0000 I REPL [replexec] Cannot select sync source because it is not ahead of me`, ""},
		{`{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I","c":"ELECTION","msg":"Dry election run succeeded","attr":{}}`, "ELECTION"},
		{`{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I","c":"CONTROL","msg":"MongoDB starting","attr":{"host":"mongo0","port":27017}}`, "PROCESS_START"},
		{`{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I","c":"REPL","msg":"Failed to complete initial sync","attr":{}}`, "INITIAL_SYNC"},
		{`{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I","c":"REPL","msg":"No initial sync required. Attempting to begin steady replication","attr":{}}`, ""},
		{`{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I","c":"MIGRATE","msg":"Starting chunk migration donation","attr":{"namespace":"lab.items"}}`, "CHUNK_MIGRATION"},
		{`{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I","c":"MIGRATE","msg":"Chunk migration data fetch start","attr":{}}`, "CHUNK_MIGRATION"},
		{`{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I","c":"SHARDING","msg":"Migration finished","attr":{}}`, "CHUNK_MIGRATION"},
		{`{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I","c":"INITSYNC","msg":"Initial sync done","attr":{}}`, "INITIAL_SYNC"},
		{`{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I","c":"INITSYNC","msg":"Initial syncer oplog truncation finished","attr":{}}`, "INITIAL_SYNC"},
		{`{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I","c":"CONTROL","msg":"mongod startup complete","attr":{}}`, ""},
		{`{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I","c":"CONTROL","msg":"Shutting down the ShardingInitializationMongoD","attr":{}}`, ""},
		{`{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I","c":"SHARDING","msg":"Shutting down the MigrationUtilExecutor","attr":{}}`, ""},
		{`{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I","c":"CONTROL","msg":"Now exiting","attr":{}}`, "PROCESS_SHUTDOWN"},
		{`{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I","c":"ELECTION","msg":"Not starting an election, since we are not an electable single node"}`, ""},
	}
	for _, tc := range cases {
		ev := ParseLine("node.log", tc.line, ctx)
		got := ""
		if ev != nil {
			got = ev.EventType
		}
		if got != tc.want {
			t.Errorf("line %q: got %q want %q", tc.line, got, tc.want)
		}
		if ev != nil && strings.Contains(tc.line, "Failed to complete initial sync") && ev.Status != "FAILURE" {
			t.Errorf("failed initial sync status = %s", ev.Status)
		}
		if ev != nil && strings.Contains(tc.line, "Initial sync done") && ev.Status != "SUCCESS" {
			t.Errorf("initial sync done status = %s", ev.Status)
		}
		if ev != nil && strings.Contains(tc.line, "oplog truncation finished") && ev.Status == "SUCCESS" {
			t.Errorf("oplog truncation was marked SUCCESS")
		}
	}
	rollbackStable := ParseLine("node.log", `{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I","c":"WTRECOV","msg":"WiredTiger message","attr":{"message":"0ms for the rollback to stable"}}`, &ScanContext{})
	if rollbackStable != nil {
		t.Errorf("rollback to stable classified as %s", rollbackStable.EventType)
	}
}

func TestDonorMigrationKeepsNamespace(t *testing.T) {
	ctx := &ScanContext{}
	start := ParseLine("donor.log", `{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I","c":"MIGRATE","msg":"Starting chunk migration donation","attr":{"requestParameters":{"_shardsvrMoveRange":"demo.a"}}}`, ctx)
	if start == nil || !strings.Contains(start.Details, "namespace=demo.a") {
		t.Fatalf("donor start details = %#v", start)
	}
	done := ParseLine("donor.log", `{"t":{"$date":"2024-06-01T12:00:01.000Z"},"s":"I","c":"MIGRATE","msg":"Migration succeeded and updated collection placement version","attr":{"migrationId":{"uuid":{"$uuid":"8d9eb34a-12c2-433d-9eeb-86bc0ca02437"}}}}`, ctx)
	if done == nil || !strings.Contains(done.Details, "namespace=demo.a") || !strings.Contains(done.Details, "phase=complete") {
		t.Fatalf("donor complete details = %#v", done)
	}
}

func TestLegacyTextLogKeepsReplicaSetName(t *testing.T) {
	ctx := &ScanContext{}
	ParseLine("n.log", `2024-06-01T12:00:00.000+0000 I  CONTROL  [initandlisten] options: { replication: { replSet: "rs42" } }`, ctx)
	ParseLine("n.log", `2024-06-01T12:00:01.000+0000 I  STORAGE  [initandlisten] createCollection: local.replset.election with generated UUID: 36e19327-468a-4a83-b351-a6c78d00fd4d`, ctx)
	if ctx.RSName != "rs42" {
		t.Fatalf("RSName = %q, want rs42", ctx.RSName)
	}
}

func TestNodeLabelKeepsIPv4AndDistinguishesPaths(t *testing.T) {
	ip := &ScanContext{ServerHost: "192.168.1.10"}
	if got := ip.NodeLabel(); got != "192.168.1.10" {
		t.Fatalf("IPv4 label = %q", got)
	}
	a := &ScanContext{SourcePath: "/node-a/mongod.log"}
	b := &ScanContext{SourcePath: "/node-b/mongod.log"}
	if a.NodeLabel() == b.NodeLabel() {
		t.Fatalf("paths collapsed to %q", a.NodeLabel())
	}
}

func TestInitialSyncStatusTextLogs(t *testing.T) {
	cases := []struct {
		msg  string
		want string
	}{
		{`Initial Sync Attempt Statistics: { failedInitialSyncAttempts: 0, maxFailedInitialSyncAttempts: 10 }`, "INFO"},
		{`Finished fetching oplog during initial sync: CallbackCanceled: error in fetcher batch callback: oplog fetcher is shutting down.`, "INFO"},
		{`Finished fetching oplog during initial sync: HostUnreachable: error in fetcher batch callback`, "FAILURE"},
		{`Initial sync attempt failed -- attempts left: 9 cause: HostUnreachable`, "FAILURE"},
		{`initial sync done; took 1s.`, "SUCCESS"},
	}
	for _, tc := range cases {
		ev := ParseLine("n.log", "2024-06-01T12:00:00.000+0000 I  INITSYNC [replication-0] "+tc.msg, &ScanContext{})
		if ev == nil {
			t.Errorf("%q: no event", tc.msg)
			continue
		}
		if ev.EventType != "INITIAL_SYNC" || string(ev.Status) != tc.want {
			t.Errorf("%q: got %s/%s want INITIAL_SYNC/%s", tc.msg, ev.EventType, ev.Status, tc.want)
		}
	}
}

func TestControlCharactersAreRemovedFromIdentity(t *testing.T) {
	ctx := &ScanContext{}
	ev := ParseLine("n.log", `{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I","c":"CONTROL","msg":"MongoDB starting","attr":{"host":"mo\u001b[2Jngo0","port":27017}}`, ctx)
	if ev == nil {
		t.Fatal("no event")
	}
	for _, s := range []string{ev.Details, ctx.NodeLabel(), ctx.HostPort()} {
		if strings.ContainsRune(s, 0x1b) {
			t.Errorf("escape byte left in %q", s)
		}
	}
	if ctx.NodeLabel() == "" {
		t.Error("node label is empty")
	}
}

// Records from a real MongoDB 7.0 migration that failed with ExceededTimeLimit.
func TestFailedMigrationIsReportedAsFailure(t *testing.T) {
	const prefix = `{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I",`
	cases := []struct {
		rest   string
		status string
		phase  string
	}{
		{`"c":"SHARDING","id":22016,"msg":"Starting chunk migration donation","attr":{"requestParameters":{"_shardsvrMoveRange":"demo.a"}}}`, "INFO", "phase=start"},
		{`"c":"MIGRATE","id":21998,"msg":"Error during migration","attr":{"error":"ExceededTimeLimit: Failed to delete orphaned demo.a range"}}`, "FAILURE", "phase=abort"},
		{`"c":"MIGRATE","id":23893,"msg":"MigrationCoordinator delivering decision to self and to recipient","attr":{"decision":"aborted","migrationId":{"uuid":{"$uuid":"19ca4433-8dd7-490e-a4d2-e4c37029a264"}}}}`, "FAILURE", "phase=abort"},
		{`"c":"SHARDING","id":23777,"msg":"Error while doing moveChunk","attr":{"error":"OperationFailed: Data transfer error: ExceededTimeLimit"}}`, "FAILURE", "phase=abort"},
		{`"c":"MIGRATE","id":23893,"msg":"MigrationCoordinator delivering decision to self and to recipient","attr":{"decision":"committed"}}`, "INFO", "phase=progress"},
	}
	ctx := &ScanContext{}
	for _, tc := range cases {
		ev := ParseLine("n.log", prefix+tc.rest, ctx)
		if ev == nil {
			t.Errorf("%s: no event", tc.rest)
			continue
		}
		if ev.EventType != "CHUNK_MIGRATION" || string(ev.Status) != tc.status || !strings.Contains(ev.Details, tc.phase) {
			t.Errorf("%s: got %s/%s %q, want CHUNK_MIGRATION/%s %s", tc.rest, ev.EventType, ev.Status, ev.Details, tc.status, tc.phase)
		}
	}
}
