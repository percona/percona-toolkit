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

package fingerprinter

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/percona/percona-toolkit/src/go/mongolib/proto"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	maxDepthLevel = 10
)

// Fingerprint models the MongnDB query fingerprint result fields.
type Fingerprint struct {
	Namespace   string
	Operation   string
	Collection  string
	Database    string
	Keys        string
	Fingerprint string
}

// Fingerprinter holds unexported fields and public methods for fingerprinting queries.
type Fingerprinter struct {
	keyFilters []string
}

// DefaultKeyFilters returns the default keys used to filter out some keys
// from the fingerprinter.
func DefaultKeyFilters() []string {
	return []string{"^shardVersion$"}
}

// NewFingerprinter returns a new Fingerprinter object
func NewFingerprinter(keyFilters []string) *Fingerprinter {
	return &Fingerprinter{
		keyFilters: keyFilters,
	}
}

// Fingerprint process a query input to build it's fingerprint.
func (f *Fingerprinter) Fingerprint(doc proto.SystemProfile) (Fingerprint, error) {
	realQuery, err := GetQueryFieldD(doc)
	if err != nil {
		return Fingerprint{}, err
	}
	retKeys := keys(realQuery, f.keyFilters)

	// Proper way to detect if protocol used is "op_msg" or "op_command"
	// would be to look at "doc.Protocol" field,
	// however MongoDB 3.0 doesn't have that field
	// so we need to detect protocol by looking at actual data.
	query := doc.Query
	if len(doc.Command) > 0 {
		query = doc.Command
	}

	// if there is a sort clause in the query, we have to add all fields in the sort
	// fields list that are not in the query keys list (retKeys)
	if sortKeys, ok := proto.ShallowMap(query)["sort"]; ok {
		sortKeys := keys(sortKeys, f.keyFilters)
		retKeys = append(retKeys, sortKeys...)
	}

	// if there is a orderby clause in the query, we have to add all fields in the sort
	// fields list that are not in the query keys list (retKeys)
	if sortKeys, ok := proto.ShallowMap(query)["orderby"]; ok {
		sortKeys := keys(sortKeys, f.keyFilters)
		retKeys = append(retKeys, sortKeys...)
	}

	// Extract operation, collection, database and namespace
	op := ""
	collection := ""
	database := ""
	batch := false
	ns := strings.SplitN(doc.Ns, ".", 2)
	if len(ns) > 0 {
		database = ns[0]
	}
	if len(ns) == 2 {
		collection = ns[1]
	}

	switch doc.Op {
	case "msg":
		op = doc.Op
		if len(query) > 0 {
			switch query[0].Key {
			case "update":
				op = "update"
			case "delete":
				op = "remove"
			case "insert":
				op = "insert"
				retKeys = nil
			}
		}
	case "remove", "update":
		op = doc.Op
	case "insert":
		op = doc.Op
		retKeys = []string{}
	case "query":
		// EXPLAIN MongoDB 2.6:
		// "query" : {
		//   "query" : {
		//
		//   },
		//	 "$explain" : true
		// },
		if _, ok := proto.ShallowMap(doc.Query)["$explain"]; ok {
			op = "explain"
			database = ""
			collection = ""
			break
		}
		op = "find"
	case "command":
		if len(query) == 0 {
			break
		}
		// first key is operation type
		op = query[0].Key
		collection, _ = query[0].Value.(string)
		switch op {
		case "group":
			retKeys = []string{}
			if g, ok := proto.ShallowMap(query)["group"]; ok {
				m, err := asMap(g)
				if err != nil {
					return Fingerprint{}, err
				}

				if f, ok := m["key"]; ok {
					retKeys = append(retKeys, keys(f, []string{})...)
				}
				if f, ok := m["cond"]; ok {
					retKeys = append(retKeys, keys(f, []string{})...)
				}
				if f, ok := m["ns"]; ok {
					if ns, ok := f.(string); ok {
						collection = ns
					}
				}
			}
		case "distinct":
			if key, ok := proto.ShallowMap(query)["key"]; ok {
				if k, ok := key.(string); ok {
					retKeys = append(retKeys, k)
				}
			}
		case "aggregate":
			retKeys = []string{}
			if v, ok := proto.ShallowMap(query)["pipeline"]; ok {
				retKeys = append(retKeys, keys(v, []string{})...)
			}
		case "geoNear":
			retKeys = []string{}
		case "explain":
			database = ""
			collection = ""
			retKeys = []string{}
		case "$eval":
			op = "eval"
			collection = ""
			retKeys = []string{}
		case "drop":
			retKeys = []string{}
		case "createIndexes":
			retKeys = []string{}
		case "bulkWrite":
			batch = true
			retKeys = nil
		case "update", "delete":
			// Command level entry of a write batch (MongoDB logs it apart from its statements).
			// With OP_MSG the statements are a separate document sequence and are not included.
			batch = true
			retKeys = []string{}
			if statements, ok := proto.ShallowMap(query)[op+"s"].(bson.A); ok {
				for _, st := range statements {
					if m, err := asMap(st); err == nil {
						retKeys = append(retKeys, keys(m["q"], f.keyFilters)...)
					}
				}
			}
		}
	default:
		op = doc.Op
		retKeys = []string{}
	}

	sort.Strings(retKeys)
	retKeys = deduplicate(retKeys)
	keys := strings.Join(retKeys, ",")
	op = strings.ToUpper(op)

	parts := []string{}
	if op != "" {
		parts = append(parts, op)
	}
	if collection != "" {
		parts = append(parts, collection)
	}
	if keys != "" {
		parts = append(parts, keys)
	}
	if batch {
		parts = append(parts, "(batch)")
	}
	ns = []string{}
	if database != "" {
		ns = append(ns, database)
	}
	if collection != "" {
		ns = append(ns, collection)
	}
	fp := Fingerprint{
		Operation:   op,
		Namespace:   strings.Join(ns, "."),
		Database:    database,
		Collection:  collection,
		Keys:        keys,
		Fingerprint: strings.Join(parts, " "),
	}

	return fp, nil
}

func keys(query interface{}, keyFilters []string) []string {
	return getKeys(query, keyFilters, 0)
}

func getKeys(query interface{}, keyFilters []string, level int) []string {
	ks := []string{}
	var q []bson.M
	switch v := query.(type) {
	case bson.M:
		q = append(q, v)
	case bson.D:
		for _, intval := range v {
			ks = append(ks, getKeys(intval, keyFilters, level+1)...)
		}
		return ks
	case []bson.M:
		q = v
	case bson.A:
		for _, intval := range v {
			ks = append(ks, getKeys(intval, keyFilters, level+1)...)
		}
		return ks
	case bson.E:
		if matched, _ := regexp.MatchString("^\\$", v.Key); !matched {
			ks = append(ks, v.Key)
		}

		ks = append(ks, getKeys(v.Value, keyFilters, level+1)...)
		return ks
	default:
		return ks
	}

	if level <= maxDepthLevel {
		for i := range q {
			for key, value := range q[i] {
				if shouldSkipKey(key, keyFilters) {
					continue
				}
				if !strings.HasPrefix(key, "$") {
					ks = append(ks, key)
				}

				ks = append(ks, getKeys(value, keyFilters, level+1)...)
			}
		}
	}
	return ks
}

// Check if a particular key should be excluded from the analysis based on the filters.
func shouldSkipKey(key string, keyFilters []string) bool {
	for _, filter := range keyFilters {
		if matched, _ := regexp.MatchString(filter, key); matched {
			return true
		}
	}
	return false
}

func deduplicate(s []string) (r []string) {
	m := map[string]struct{}{}

	for _, v := range s {
		if _, seen := m[v]; !seen {
			r = append(r, v)
			m[v] = struct{}{}
		}
	}

	return r
}

// GetQueryFieldD returns the correct field to build the fingerprint, based on the operation.
func GetQueryFieldD(doc proto.SystemProfile) (bson.M, error) {
	// Proper way to detect if protocol used is "op_msg" or "op_command"
	// would be to look at "doc.Protocol" field,
	// however MongoDB 3.0 doesn't have that field
	// so we need to detect protocol by looking at actual data.
	query := doc.Query
	if len(doc.Command) > 0 {
		query = doc.Command
		if doc.Op == "update" || doc.Op == "remove" {
			return asMap(proto.ShallowMap(query)["q"])
		}
	}

	// "query" in MongoDB 3.0 can look like this:
	// {
	//  	"op" : "query",
	//  	"ns" : "test.coll",
	//  	"query" : {
	//  		"a" : 1
	//  	},
	// 		...
	// }
	//
	// but also it can have "query" subkey like this:
	// {
	//  	"op" : "query",
	//  	"ns" : "test.coll",
	//  	"query" : {
	//  		"query" : {
	//  			"$and" : [
	//  			]
	//  		},
	//  		"orderby" : {
	//  			"k" : -1
	//  		}
	//  	},
	// 		...
	// }
	//
	if squery, ok := proto.ShallowMap(query)["query"]; ok {
		return asMap(squery)
	}

	// "query" in MongoDB 3.2+ is better structured and always has a "filter" subkey:
	if squery, ok := proto.ShallowMap(query)["filter"]; ok {
		return asMap(squery)
	}

	// {"ns":"test.system.js","op":"query","query":{"find":"system.js"}}
	if len(query) == 1 && query[0].Key == "find" {
		return bson.M{}, nil
	}

	return proto.ShallowMap(query), nil
}

func asMap(field interface{}) (bson.M, error) {
	switch v := field.(type) {
	case bson.M:
		return v, nil
	case bson.D:
		return proto.ShallowMap(v), nil
	default:
		return nil, fmt.Errorf("don't know how to handle %T", v)
	}
}
