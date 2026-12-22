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
	"github.com/stretchr/testify/require"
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
		{{Key: "f1", Value: 1}, {Key: "f2", Value: -1}, {Key: "f3", Value: 1}, {Key: "f4", Value: 1}},
		{{Key: "f3", Value: -1}},
		{{Key: "f4", Value: -1}},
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

func TestIsSystemDB(t *testing.T) {
	assert.True(t, IsSystemDB("admin"))
	assert.True(t, IsSystemDB("config"))
	assert.True(t, IsSystemDB("local"))
	assert.False(t, IsSystemDB("myapp"))
}

func TestIsSystemCollection(t *testing.T) {
	assert.True(t, IsSystemCollection("system.profile"))
	assert.True(t, IsSystemCollection("system.js"))
	assert.False(t, IsSystemCollection("orders"))
	assert.False(t, IsSystemCollection("users"))
}

func TestCollectionNamesSkipsViews(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client, err := tu.TestClient(ctx, tu.MongoDBStandalonePort)
	require.NoError(t, err)

	defer client.Disconnect(ctx) //nolint:errcheck

	const dbname = "test_collection_names"

	db := client.Database(dbname)
	require.NoError(t, db.Drop(ctx))

	defer db.Drop(ctx) //nolint:errcheck

	require.NoError(t, db.CreateCollection(ctx, "orders"))
	require.NoError(t, db.CreateView(ctx, "orders_view", "orders", mongo.Pipeline{}))

	names, err := CollectionNames(ctx, client, dbname)
	require.NoError(t, err)
	assert.Contains(t, names, "orders")
	assert.NotContains(t, names, "orders_view")
}

func TestCollectShardKeys(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client, err := tu.TestClient(ctx, tu.MongoDBStandalonePort)
	require.NoError(t, err)

	defer client.Disconnect(ctx) //nolint:errcheck

	config := client.Database("config")
	ids := bson.M{"_id": bson.M{"$regex": "^test_shard_keys[.]"}}
	cleanup := func() {
		for _, name := range []string{"collections", "cache.collections"} {
			_, _ = config.Collection(name).DeleteMany(ctx, ids)
		}
	}
	cleanup()

	defer cleanup()

	_, err = config.Collection("collections").InsertMany(ctx, []interface{}{
		bson.M{"_id": "test_shard_keys.hashed", "key": bson.M{"_id": "hashed"}},
		bson.M{"_id": "test_shard_keys.dropped", "key": bson.M{"a": int32(1)}, "dropped": true},
		bson.M{"_id": "test_shard_keys.moved", "key": bson.M{"_id": int32(1)}, "unsplittable": true},
	})
	require.NoError(t, err)
	_, err = config.Collection("cache.collections").InsertOne(ctx,
		bson.M{"_id": "test_shard_keys.ranged", "key": bson.M{"region": int32(1)}})
	require.NoError(t, err)

	keys, err := CollectShardKeys(ctx, client)
	require.NoError(t, err)
	assert.Equal(t, bson.D{{Key: "_id", Value: "hashed"}}, keys["test_shard_keys.hashed"])
	assert.Equal(t, bson.D{{Key: "region", Value: int32(1)}}, keys["test_shard_keys.ranged"])
	assert.NotContains(t, keys, "test_shard_keys.dropped")
	assert.NotContains(t, keys, "test_shard_keys.moved")
}

func TestIndexStatKeyJSON(t *testing.T) {
	key := bson.D{{Key: "f1", Value: 1}, {Key: "f2", Value: -1}}
	doc, err := bson.Marshal(bson.D{{Key: "key", Value: key}, {Key: "spec", Value: bson.D{{Key: "key", Value: key}}}})
	assert.NoError(t, err)

	var stat IndexStat
	assert.NoError(t, bson.Unmarshal(doc, &stat))

	want := `[{"Key":"f1","Value":1},{"Key":"f2","Value":-1}]`

	for _, k := range []interface{}{stat.Key, stat.Spec.Key, IndexAnalysis{IndexKey: stat.Key}.IndexKey} {
		got, err := json.Marshal(k)
		assert.NoError(t, err)
		assert.Equal(t, want, string(got))
	}
}
