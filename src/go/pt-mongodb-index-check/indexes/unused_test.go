// This program is copyright 2022-2026 Percona LLC and/or its affiliates.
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

package indexes

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	tu "github.com/percona/percona-toolkit/src/go/internal/testutils"
)

func TestUnusedIndexes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client, err := tu.TestClient(ctx, tu.MongoDBShard1PrimaryPort)
	if err != nil {
		t.Fatalf("cannot get a new MongoDB client: %s", err)
	}

	dbname := "test_db"
	collname := "test_col"

	database := client.Database(dbname)
	database.Drop(ctx)       //nolint:errcheck
	defer database.Drop(ctx) //nolint:errcheck

	testCases := []bson.D{
		{{"f1", 1}, {"f2", -1}, {"f3", 1}, {"f4", 1}},
		{{"f3", -1}},
		{{"f4", -1}},
	}

	errCount := 0
	for i, tc := range testCases {
		mod := mongo.IndexModel{
			Keys:    tc,
			Options: options.Index().SetName(fmt.Sprintf("idx_%02d", i)),
		}
		_, err := database.Collection(collname).Indexes().CreateOne(ctx, mod)
		if err != nil {
			errCount++
		}
	}

	for i := 0; i < 100; i++ {
		_, err = database.Collection(collname).InsertOne(ctx,
			bson.M{"f1": rand.Int63n(1000), "f2": rand.Int63n(1000), "f3": rand.Int63n(1000), "f4": rand.Int63n(1000)})
		assert.NoError(t, err)
	}

	// Make use of idx_02: {"f4": -1} to exclude it from the results so we ensure only unused indexes
	// are being listed.
	_, err = database.Collection(collname).Find(ctx, bson.M{"f4": bson.M{"$gt": 500}})
	assert.NoError(t, err)

	want := []string{"idx_00", "idx_01"}

	ui, err := FindUnused(ctx, client, dbname, collname)
	assert.NoError(t, err)

	got := make([]string, 0, len(ui))
	for _, idx := range ui {
		// compare only names because the index struct has a timestamp in it and it is variable.
		got = append(got, idx.Name)
	}

	sort.Strings(got)

	assert.Equal(t, want, got)
}

func TestIndexStatKeyJSON(t *testing.T) {
	key := bson.D{{Key: "f1", Value: 1}, {Key: "f2", Value: -1}}
	doc, err := bson.Marshal(bson.D{{Key: "key", Value: key}, {Key: "spec", Value: bson.D{{Key: "key", Value: key}}}})
	assert.NoError(t, err)

	var stat IndexStat
	assert.NoError(t, bson.Unmarshal(doc, &stat))

	want := `[{"Key":"f1","Value":1},{"Key":"f2","Value":-1}]`

	for _, k := range []IndexKey{stat.Key, stat.Spec.Key} {
		got, err := json.Marshal(k)
		assert.NoError(t, err)
		assert.Equal(t, want, string(got))
	}
}
