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

package proto_test

import (
	"testing"

	"github.com/percona/percona-toolkit/src/go/mongolib/proto"
	"github.com/stretchr/testify/assert"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestShallowMap(t *testing.T) {
	nested := bson.D{{Key: "x", Value: 1}}
	m := proto.ShallowMap(bson.D{{Key: "a", Value: 1}, {Key: "q", Value: nested}, {Key: "a", Value: 2}})
	assert.Equal(t, bson.M{"a": 2, "q": nested}, m)
	assert.IsType(t, bson.D{}, m["q"])
	assert.NotNil(t, proto.ShallowMap(nil))
}
