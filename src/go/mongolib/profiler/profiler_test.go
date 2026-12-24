// This program is copyright 2016-2026 Percona LLC and/or its affiliates.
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

package profiler

import (
	"context"
	"log"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	tu "github.com/percona/percona-toolkit/src/go/internal/testutils"
	"github.com/percona/percona-toolkit/src/go/lib/tutil"
	"github.com/percona/percona-toolkit/src/go/mongolib/fingerprinter"
	"github.com/percona/percona-toolkit/src/go/mongolib/stats"
	"github.com/percona/percona-toolkit/src/go/pt-mongodb-query-digest/filter"
)

const (
	samples = "/src/go/tests/"
)

type testVars struct {
	RootPath string
}

var vars testVars

func parseDate(dateStr string) time.Time {
	date, _ := time.Parse(time.RFC3339Nano, dateStr)
	return date
}

func TestMain(m *testing.M) {
	var err error
	if vars.RootPath, err = tutil.RootPath(); err != nil {
		log.Printf("cannot get root path: %s", err.Error())
		os.Exit(1)
	}
	code := m.Run()
	os.Exit(code)
}

func TestMissingProfileFields(t *testing.T) {
	cursor, err := mongo.NewCursorFromDocuments([]interface{}{
		bson.M{"ns": "shop.orders", "op": "query", "command": bson.M{"find": "orders"}, "planSummary": "COLLSCAN", "appName": "api"},
		bson.M{"ns": "shop.orders", "op": "insert", "command": bson.M{"insert": "orders"}},
	}, nil, nil)
	require.NoError(t, err)
	s := stats.New(fingerprinter.NewFingerprinter(fingerprinter.DefaultKeyFilters()))
	p := NewProfiler(cursor, nil, nil, s)
	p.Start(context.Background())
	queries := <-p.QueriesChan()
	require.Len(t, queries, 2)
	for _, q := range queries {
		if q.Operation == "INSERT" {
			assert.Empty(t, q.AppNames)
			assert.Zero(t, q.CollScanCount)
			return
		}
	}
	t.Fatal("missing insert")
}

func TestRegularIterator(t *testing.T) {
	ctx := context.Background()
	client, err := tu.TestClient(ctx, tu.MongoDBShard1PrimaryPort)
	require.NoError(t, err)

	database := "test"
	// Disable the profiler and drop the db. This should also remove the system.profile collection
	// so the stats should be re-initialized
	res := client.Database("admin").RunCommand(ctx, bson.M{"profile": 0})
	if res.Err() != nil {
		t.Fatalf("Cannot enable profiler: %s", res.Err())
	}
	err = client.Database(database).Drop(ctx)
	assert.NoError(t, err)
	err = client.Database(database).CreateCollection(ctx, "system.profile", options.CreateCollection().SetCapped(true).SetSizeInBytes(4*1024*1024))
	require.NoError(t, err)

	// re-enable the profiler
	res = client.Database("test").RunCommand(ctx, bson.D{{"profile", 2}, {"slowms", 0}})
	if res.Err() != nil {
		t.Fatalf("Cannot enable profiler: %s", res.Err())
	}

	// run some queries to have something to profile
	count := 1000
	for j := 0; j < count; j++ {
		_, err := client.Database("test").Collection("testc").InsertOne(ctx, bson.M{"number": j})
		assert.NoError(t, err)
		time.Sleep(20 * time.Millisecond)
	}

	cursor, err := client.Database(database).Collection("system.profile").Find(ctx, bson.M{})
	if err != nil {
		panic(err)
	}
	filters := []filter.Filter{}

	fp := fingerprinter.NewFingerprinter(fingerprinter.DefaultKeyFilters())
	s := stats.New(fp)
	prof := NewProfiler(cursor, filters, nil, s)
	prof.Start(ctx)

	queries := <-prof.QueriesChan()
	found := false
	valid := false

	for _, query := range queries {
		if query.Namespace == "test.testc" && query.Operation == "INSERT" {
			found = true
			if query.Fingerprint == "INSERT testc" && query.Count == count {
				valid = true
			}
			break
		}
	}

	if !found {
		t.Errorf("Insert query was not found")
	}
	if !valid {
		t.Errorf("Query stats are not valid")
	}
}
