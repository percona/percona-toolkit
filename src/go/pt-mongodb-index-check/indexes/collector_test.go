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
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"

	tu "github.com/percona/percona-toolkit/src/go/internal/testutils"
)

// TestIndexMetadataDecodesAnyExpireAfterSeconds decodes listIndexes documents
// the way CollectIndexMetadata does (cursor.All uses the same default codecs as
// bson.Unmarshal). A TTL index must decode, and be marked TTL, whatever numeric
// form expireAfterSeconds has: MongoDB stores what the user passed, and TTL
// indexes created before 5.0 can keep NaN after an upgrade.
func TestIndexMetadataDecodesAnyExpireAfterSeconds(t *testing.T) {
	tests := []struct {
		name  string
		value interface{}
	}{
		{"int32", int32(3600)},
		{"int64", int64(3600)},
		{"whole double", float64(3600)},
		{"fractional double", 3600.5},
		{"NaN", math.NaN()},
		{"int64 above int32 range", int64(math.MaxInt32) + 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := bson.Marshal(primitive.D{
				{Key: "v", Value: int32(2)},
				{Key: "key", Value: primitive.D{{Key: "createdAt", Value: int32(1)}}},
				{Key: "name", Value: "createdAt_ttl"},
				{Key: "expireAfterSeconds", Value: tt.value},
			})
			require.NoError(t, err)

			var meta indexMetadata
			require.NoError(t, bson.Unmarshal(raw, &meta), "listIndexes document must decode")

			stats := []IndexStat{{Name: "createdAt_ttl", Key: meta.Key}}
			records := BuildIndexRecords(stats, map[string]indexMetadata{meta.Name: meta}, collectionStats{}, "testdb.testcol")

			require.Len(t, records, 1)
			assert.True(t, records[0].IsTTL, "index with expireAfterSeconds must be marked TTL")
		})
	}
}

// TestCollectIndexMetadataOddExpireAfterSeconds creates TTL indexes whose
// expireAfterSeconds is not a whole int32 on a real server and checks that
// CollectIndexMetadata still reads the collection and marks them TTL.
// MongoDB before 5.0 accepts both values; later versions reject NaN when the
// index is created, but keep it on indexes created before an upgrade, so a
// value the server refuses skips its case.
func TestCollectIndexMetadataOddExpireAfterSeconds(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client, err := tu.TestClient(ctx, tu.MongoDBStandalonePort)
	require.NoError(t, err)

	defer client.Disconnect(ctx) //nolint:errcheck

	const dbname = "test_ttl_expire_after_seconds"

	db := client.Database(dbname)
	require.NoError(t, db.Drop(ctx))

	defer db.Drop(ctx) //nolint:errcheck

	tests := []struct {
		collection string
		value      float64
	}{
		{"fractional", 3600.5},
		{"nan", math.NaN()},
	}

	for _, tt := range tests {
		t.Run(tt.collection, func(t *testing.T) {
			err := db.RunCommand(ctx, primitive.D{
				{Key: "createIndexes", Value: tt.collection},
				{Key: "indexes", Value: primitive.A{
					primitive.D{
						{Key: "key", Value: primitive.D{{Key: "createdAt", Value: int32(1)}}},
						{Key: "name", Value: "createdAt_ttl"},
						{Key: "expireAfterSeconds", Value: tt.value},
					},
				}},
			}).Err()
			if err != nil {
				t.Skipf("the server refuses expireAfterSeconds %v: %s", tt.value, err)
			}

			meta, err := CollectIndexMetadata(ctx, client, dbname, tt.collection)
			require.NoError(t, err)
			require.Contains(t, meta, "createdAt_ttl")

			stats := []IndexStat{{Name: "createdAt_ttl", Key: meta["createdAt_ttl"].Key}}
			records := BuildIndexRecords(stats, meta, collectionStats{}, dbname+"."+tt.collection)

			require.Len(t, records, 1)
			assert.True(t, records[0].IsTTL, "index with expireAfterSeconds must be marked TTL")
		})
	}
}
