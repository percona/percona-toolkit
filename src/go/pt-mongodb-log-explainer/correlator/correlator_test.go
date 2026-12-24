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
