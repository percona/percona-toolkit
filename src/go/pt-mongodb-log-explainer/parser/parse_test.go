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
	"time"

	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/types"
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

// jsonLine builds a structured log line as mongod writes it.
func jsonLine(component, thread, msg, attr string) string {
	return `{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I","c":"` + component + `","id":1,"ctx":"` + thread + `","msg":"` + msg + `","attr":` + attr + `}`
}

func textLine(rest string) string { return "2024-06-01T12:00:00.000+0000 I  " + rest }

func TestEventOutcome(t *testing.T) {
	cases := []struct {
		name, line, state, want string
		status                  types.EventStatus
		details                 string
	}{
		{"stepdown command", jsonLine("COMMAND", "conn1", "Attempting to step down in response to replSetStepDown command", "{}"), "PRIMARY", "STEPDOWN", types.StatusWarn, ""},
		{"stepdown heartbeat", jsonLine("REPL", "repl", "Stepping down from primary in response to heartbeat", "{}"), "", "STEPDOWN", types.StatusWarn, ""},
		{"shutdown of a primary", jsonLine("REPL", "Sig", "Stepping down the ReplicationCoordinator for shutdown", "{}"), "PRIMARY", "STEPDOWN", types.StatusWarn, ""},
		{"shutdown of a secondary", jsonLine("REPL", "Sig", "Stepping down the ReplicationCoordinator for shutdown", "{}"), "SECONDARY", "REPL", types.StatusInfo, ""},
		{"lost election", jsonLine("ELECTION", "repl", "Lost election", `{"isDryRun":false}`), "", "ELECTION_FAIL", types.StatusFailure, "isDryRun=false"},
		{"lost election reason", jsonLine("ELECTION", "repl", "Not becoming primary, we received insufficient votes", "{}"), "", "ELECTION", types.StatusInfo, "insufficient votes"},
		{"rollback start", jsonLine("REPL", "bg", "Starting rollback due to fetcher error", "{}"), "", "ROLLBACK", types.StatusWarn, ""},
		{"rollback done", jsonLine("REPL", "bg", "Rollback successful", "{}"), "", "ROLLBACK", types.StatusSuccess, ""},
		{"peer down", jsonLine("REPL", "repl", "Member is now in state DOWN", `{"hostAndPort":"b:27017"}`), "", "MEMBER_UNREACHABLE", types.StatusFailure, "peer=b:27017 state=DOWN"},
		{"peer RS_DOWN", jsonLine("REPL", "repl", "Member is now in state RS_DOWN", `{"hostAndPort":"b:27017"}`), "", "MEMBER_UNREACHABLE", types.StatusFailure, "state=DOWN"},
		{"peer state", jsonLine("REPL", "repl", "Member is in new state", `{"hostAndPort":"b:27017","newState":"PRIMARY"}`), "", "MEMBER_STATE", types.StatusInfo, "peer=b:27017 state=PRIMARY"},
		{"no majority", jsonLine("REPL", "repl", "Can't see a majority of the set, relinquishing primary", "{}"), "", "QUORUM_LOSS", types.StatusFailure, ""},
		{"index build waiting", jsonLine("INDEX", "conn1", "Index build: waiting for index build to complete", `{"namespace":"db.a"}`), "", "", "", ""},
		{"mongos start", jsonLine("CONTROL", "mongosMain", "Build Info", `{"buildInfo":{"version":"8.0.4"}}`), "", "PROCESS_START", types.StatusSuccess, "mongos"},
		{"mongod build info", jsonLine("CONTROL", "initandlisten", "Build Info", `{"buildInfo":{"version":"8.0.4"}}`), "", "", "", ""},

		{"text recovery from rollback", textLine("REPL     [rsBackgroundSync] transition to SECONDARY from ROLLBACK"), "", "SECONDARY_TRANSITION", types.StatusInfo, ""},
		{"text shutdown of a secondary", textLine("REPL     [signalProcessingThread] Stepping down the ReplicationCoordinator for shutdown, waitTime: 10000ms"), "SECONDARY", "", "", ""},
		{"text host named election", textLine("REPL_HB  [replexec-0] Heartbeat to election-down-2:27017 failed after 2 retries"), "", "HEARTBEAT_FAIL", types.StatusFailure, ""},
		{"text host named rollback", textLine("REPL     [rsBackgroundSync] Changed sync source from empty to rollback-primary-3:27017"), "", "SYNC_SOURCE_CHANGE", types.StatusInfo, ""},
		{"text user named election", textLine("ACCESS   [conn4] authentication failed for election on admin"), "", "AUTH_FAILURE", types.StatusFailure, ""},
		{"text write that says stepped down", textLine("WRITE    [conn4] insert shop.notes { t: 'he stepped down' }"), "", "", "", ""},
		{"truncated JSON", `{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I","c":"COMMAND","msg":"Slow query","attr":{"ns":"db.rollb`, "", "", "", ""},
		{"auth failure", jsonLine("ACCESS", "conn1", "Authentication failed", "{}"), "", "AUTH_FAILURE", types.StatusFailure, ""},
		{"slow query", jsonLine("COMMAND", "conn1", "Slow query", `{"ns":"db.a","durationMillis":1234567}`), "", "SLOW_QUERY", types.StatusWarn, "durationMillis=1234567"},
		{"initiate", jsonLine("REPL", "conn1", "replSetInitiate admin command received from client", "{}"), "", "RS_INITIATE", types.StatusSuccess, ""},
		{"config", jsonLine("REPL", "conn1", "New replica set config in use", `{"config":{"_id":"rs0","version":3,"members":[{"_id":0,"host":"a:1"},{"_id":1,"host":"b:1"}]}}`), "", "RS_CONFIG", types.StatusInfo, "version=3 members=2"},
		{"text stepdown", textLine("REPL     [conn5] stepping down self from primary; stepping down to secondary"), "", "STEPDOWN", types.StatusWarn, ""},
		{"text peer down", textLine("REPL     [replexec-0] Member b:27017 is now in state RS_DOWN - SocketException: Host not found"), "", "MEMBER_UNREACHABLE", types.StatusFailure, "peer=b:27017 state=DOWN"},
		{"text config", textLine(`REPL     [conn2] New replica set config in use: { _id: "rs0", members: [ { _id: 0, host: "a:27017" } ], settings: { heartbeatTimeoutSecs: 10, electionTimeoutMillis: 10000 } }`), "", "RS_CONFIG", types.StatusInfo, ""},
		{"text own state", textLine("REPL     [rsSync-0] transition to RECOVERING from STARTUP2"), "", "MEMBER_STATE", types.StatusInfo, "newState=RECOVERING"},
		{"text lost election", textLine("ELECTION [replexec-3] Lost election"), "", "ELECTION_FAIL", types.StatusFailure, ""},
		{"text election collection", textLine("INDEX    [initandlisten] index build: done building index _id_ on ns local.replset.election"), "", "", "", ""},
		{"text user collection named rollback", textLine("COMMAND  [conn9] CMD: drop shop.rollback"), "", "", "", ""},
		{"text pool shutdown", textLine("NETWORK  [signalProcessingThread] Shutting down the global connection pool"), "", "", "", ""},
		{"text heartbeat request", textLine(`REPL     [conn2] Scheduling remote command request for initiate quorum check: { replSetHeartbeat: "rs0", timeout: 1 }`), "", "", "", ""},
	}
	for _, tc := range cases {
		ev := ParseLine("node.log", tc.line, &ScanContext{State: tc.state})
		if ev == nil {
			if tc.want != "" {
				t.Errorf("%s: no event, want %s", tc.name, tc.want)
			}
			continue
		}
		if ev.EventType != tc.want || ev.Status != tc.status || !strings.Contains(ev.Details, tc.details) {
			t.Errorf("%s: got %s %s %q, want %s %s %q", tc.name, ev.EventType, ev.Status, ev.Details, tc.want, tc.status, tc.details)
		}
	}
}

func TestMongosShutdown(t *testing.T) {
	line := jsonLine("CONTROL", "SignalHandler", "Shutting down", `{"exitCode":0}`)
	if ev := ParseLine("m.log", line, &ScanContext{Process: "mongos"}); ev == nil || ev.EventType != "PROCESS_SHUTDOWN" {
		t.Errorf("mongos shutdown = %#v", ev)
	}
	// mongod writes the same line and then "Now exiting", which is the one that counts.
	if ev := ParseLine("d.log", line, &ScanContext{Process: "mongod"}); ev != nil {
		t.Errorf("mongod reported the stop twice: %s", ev.EventType)
	}
}

func TestLegacyMongosExitCode(t *testing.T) {
	ev := ParseLine("m.log", textLine("CONTROL  [mongosMain] shutting down with code:48"), &ScanContext{Process: "mongos"})
	if ev == nil || ev.EventType != "PROCESS_SHUTDOWN" {
		t.Errorf("mongos stop = %#v", ev)
	}
}

func TestDonorNamespaceFromTextRequest(t *testing.T) {
	ev := ParseLine("donor.log", jsonLine("MIGRATE", "conn1", "Starting chunk migration donation", `{"requestParameters":"ns: demo.a, [{ k: 1 }, { k: 2 }), fromShard: s0, toShard: s1"}`), &ScanContext{})
	if ev == nil || !strings.Contains(ev.Details, "namespace=demo.a") {
		t.Fatalf("details = %#v", ev)
	}
}

func TestBindIPs(t *testing.T) {
	ctx := &ScanContext{}
	ctx.setBindIPs("localhost,db1.example.com,127.0.0.1,10.0.0.5, 192.168.7.7")
	if got := strings.Join(ctx.BindIPs, " "); got != "10.0.0.5 192.168.7.7" {
		t.Errorf("BindIPs = %q", got)
	}
}

func TestFallbackLabelsStayDistinct(t *testing.T) {
	labels := FallbackLabels([]string{"node-a/log/mongod.log", "node-b/log/mongod.log", "node-c/other/mongod.log"})
	if labels["node-a/log/mongod.log"] == labels["node-b/log/mongod.log"] {
		t.Errorf("different files share the label %q", labels["node-a/log/mongod.log"])
	}
	if labels["node-c/other/mongod.log"] != "other/mongod" {
		t.Errorf("label = %q", labels["node-c/other/mongod.log"])
	}
}

func TestInitialSyncAttemptCounterIsNotAFailure(t *testing.T) {
	for line, want := range map[string]types.EventStatus{
		"initial sync done; took 5s. failedInitialSyncAttempts: 0":  types.StatusSuccess,
		"initial sync done; took 5s. failedInitialSyncAttempts: 2":  types.StatusSuccess,
		"initial sync attempt failed. failedInitialSyncAttempts: 1": types.StatusFailure,
	} {
		ev := ParseLine("n.log", "2024-06-01T12:00:00.000+0000 I  REPL     [r] "+line, &ScanContext{})
		if ev == nil || ev.Status != want {
			t.Errorf("%q: got %+v, want %s", line, ev, want)
		}
	}
}

func TestMonitoredReplicaSetsAreNotTheNodesOwn(t *testing.T) {
	const ts = "2024-06-01T12:00:00.000+0000 I  "
	cases := []struct{ own, other string }{
		{"", `{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I","c":"SHARDING","ctx":"mongosMain","msg":"Updated set view","attr":{"setName":"shard01"}}`},
		{"", ts + `NETWORK  [mongosMain] Updated set view setName:"shard01"`},
		{"", ts + "NETWORK  [mongosMain] Starting new replica set monitor for cfg/c:27019"},
		{ts + `CONTROL  [initandlisten] options: { replication: { replSet: "sh0" } }`, ts + "NETWORK  [r] Confirmed replica set for sh1 is sh1/b:27018"},
	}
	for _, tc := range cases {
		ctx := &ScanContext{}
		want := ""
		if tc.own != "" {
			ParseLine("n.log", tc.own, ctx)
			want = "sh0"
		}
		ParseLine("n.log", tc.other, ctx)
		if ctx.RSName != want {
			t.Errorf("%q: replica set %q, want %q", tc.other, ctx.RSName, want)
		}
	}
	for _, line := range []string{"REPL     [r] replica set rs0 starting up", "REPL     [r] quorum check succeeded for replica set rs0", `COMMAND  [r] command admin.$cmd command: replSetRequestVotes { replSetRequestVotes: 1, setName: "rs0", dryRun: true }`} {
		ctx := &ScanContext{}
		ParseLine("n.log", ts+line, ctx)
		if ctx.RSName != "rs0" {
			t.Errorf("%q: replica set %q, want rs0", line, ctx.RSName)
		}
	}
}

func TestErrorObjectsAreReadable(t *testing.T) {
	ev := ParseLine("n.log", `{"t":{"$date":"2024-06-01T12:00:00.000Z"},"s":"I","c":"REPL_HB","msg":"Heartbeat failed after max retries","attr":{"target":"b:27017","error":{"code":6,"codeName":"HostUnreachable","errmsg":"Error connecting to b:27017"}}}`, &ScanContext{RSName: "rs0"})
	if want := "rs=rs0 error=HostUnreachable (6): Error connecting to b:27017 target=b:27017"; ev == nil || ev.Details != want {
		t.Errorf("got %+v, want details %q", ev, want)
	}
	if got := attrText(map[string]interface{}{"b": 1.0, "a": "x"}); got != `{"a":"x","b":1}` {
		t.Errorf("other objects: %s", got)
	}
}

func TestReplSetNameFromConfigFile(t *testing.T) {
	c := &ScanContext{}
	ParseLine("a.log", jsonLine("CONTROL", "initandlisten", "Options set by command line", `{"options":{"config":"/etc/mongod.conf","replication":{"replSetName":"rs0"}}}`), c)
	if c.RSName != "rs0" {
		t.Errorf("replica set = %q, want rs0", c.RSName)
	}
}

func TestAttrTextPrintsLists(t *testing.T) {
	got := attrText([]interface{}{map[string]interface{}{"code": 6.0, "errmsg": "x"}, "y", map[string]interface{}{"reason": "<z>"}})
	if want := `[(6): x y {"reason":"<z>"}]`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestStoppedCandidateIsAnElectionEvent(t *testing.T) {
	msg := "Not running for primary, we have been superseded already"
	for _, line := range []string{jsonLine("ELECTION", "x", msg, `{}`), textLine("ELECTION [x] " + msg)} {
		if e := ParseLine("a.log", line, &ScanContext{}); e == nil || e.EventType != "ELECTION" {
			t.Errorf("%s: got %+v", line, e)
		}
	}
}

func TestNestedListIsPrintedInOnePass(t *testing.T) {
	var v interface{} = strings.Repeat("a", 1<<20)
	for i := 0; i < 5000; i++ {
		v = []interface{}{v}
	}
	start := time.Now()
	attrText(v)
	if d := time.Since(start); d > time.Second {
		t.Errorf("a deeply nested list took %s", d)
	}
}
