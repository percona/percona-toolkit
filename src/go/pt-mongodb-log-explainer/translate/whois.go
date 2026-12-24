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

package translate

import (
	"encoding/json"
	"strings"
	"time"

	"cmp"

	"github.com/percona/percona-toolkit/src/go/pt-mongodb-log-explainer/utils"
	"github.com/xlab/treeprint"
	"golang.org/x/exp/slices"
)

// isSharedName returns true for names that are shared across multiple nodes
// and would bridge unrelated identities in the whois tree (e.g. "listen:27017"
// is common to every mongod on that port, "rs:rs0" is common to every member
// of the replica set).
func isSharedName(name string) bool {
	return strings.HasPrefix(name, "listen:") || strings.HasPrefix(name, "rs:")
}

type WhoisNode struct {
	parentNode *WhoisNode            `json:"-"`
	rootNode   *WhoisNode            `json:"-"`
	nodetype   string                `json:"-"`
	Values     map[string]WhoisValue // the key here are the actual values stored for this node
}

type WhoisValue struct {
	Timestamp *time.Time            `json:"-"`          // used internally for sort order; hidden from output
	SubNodes  map[string]*WhoisNode `json:",omitempty"` // associating the next node to a type of value (uuid, ip, node name)
}

// When initiating recursion, instead of iterating over maps we should iterate over a fixed order of types
// maps orders are not guaranteed, and there are multiple paths of identifying information
// Forcing the order ultimately helps to provide repeatable output, so it helps with regression tests
// It also helps reducing graph depth, as "nodename" will have most of its information linked to it directly
var forcedIterationOrder = []string{"nodename", "hostport", "ip", "replicaset", "_id"}

func Whois(search, searchtype string) *WhoisNode {
	w := &WhoisNode{
		nodetype: searchtype,
		Values:   map[string]WhoisValue{},
	}
	w.rootNode = w
	w.Values[search] = WhoisValue{SubNodes: map[string]*WhoisNode{}}
	w.filter()
	return w
}

func (v WhoisValue) AddChildKey(parentNode *WhoisNode, nodetype, value string, timestamp time.Time) {
	child := v.SubNodes[nodetype]
	nodeNew := false
	if child == nil {
		child = &WhoisNode{
			nodetype:   nodetype,
			rootNode:   parentNode.rootNode,
			parentNode: parentNode,
			Values:     map[string]WhoisValue{},
		}
		// delaying storage, we have to make sure
		// not to store duplicate nodes first to avoid infinite recursion
		nodeNew = true
	}
	ok := child.addKey(value, timestamp)
	if nodeNew && ok {
		v.SubNodes[nodetype] = child
	}
}

func (n *WhoisNode) MarshalJSON() ([]byte, error) {
	return json.Marshal(n.Values)
}

func (n *WhoisNode) String() string {
	return n.tree().String()
}

func (n *WhoisNode) tree() treeprint.Tree {
	root := treeprint.NewWithRoot(utils.Paint(utils.GreenText, n.nodetype) + ":")
	for _, value := range n.valuesSortedByTimestamps() {
		valueData := n.Values[value]
		str := value
		if len(valueData.SubNodes) == 0 {
			root.AddNode(str)
			continue
		}
		subtree := root.AddBranch(str)

		// forcing map iteration for repeatable outputs
		for _, subNodeType := range forcedIterationOrder {
			subnode, ok := valueData.SubNodes[subNodeType]
			if ok {
				subtree.AddNode(subnode.tree())
			}
		}
	}
	return root
}

func (n *WhoisNode) valuesSortedByTimestamps() []string {
	values := []string{}
	for value := range n.Values {
		values = append(values, value)
	}

	// keep nil timestamps at the top
	slices.SortFunc(values, func(a, b string) int {
		va, vb := n.Values[a].Timestamp, n.Values[b].Timestamp
		switch {
		case va == nil && vb == nil:
			return cmp.Compare(a, b)
		case va == nil:
			return -1 // nil < non-nil
		case vb == nil:
			return 1 // non-nil > nil
		default:
			if va.Before(*vb) {
				return -1
			}
			if va.After(*vb) {
				return 1
			}
			return cmp.Compare(a, b)
		}
	})
	return values
}

func (n *WhoisNode) addKey(value string, timestamp time.Time) bool {
	storedValue := n.rootNode.GetValueData(value, n.nodetype)
	if storedValue != nil {
		if storedValue.Timestamp != nil && storedValue.Timestamp.Before(timestamp) {
			storedValue.Timestamp = &timestamp
		}
		return false
	}
	n.Values[value] = WhoisValue{Timestamp: &timestamp, SubNodes: map[string]*WhoisNode{}}
	return true
}

func (n *WhoisNode) GetValueData(search, searchType string) *WhoisValue {
	for value, valueData := range n.Values {
		if n.nodetype == searchType && search == value {
			return &valueData
		}
		// iterating over subnodes here is fine, as the value we search for should be unique
		// so the way to access don't have to be forced
		for _, nextNode := range valueData.SubNodes {
			if nextNode != nil {
				if valueData := nextNode.GetValueData(search, searchType); valueData != nil {
					return valueData
				}
			}
		}
	}
	return nil
}

func (n *WhoisNode) filter() {
	switch n.nodetype {
	case "ip":
		n.filterDBUsingIP()
	case "_id":
		n.FilterDBUsingUUID()
	case "nodename":
		n.FilterDBUsingNodeName()
	case "hostport":
		n.filterDBUsingHostPort()
	}

	for _, valueData := range n.Values {
		// see comment on "forcedIterationOrder"
		for _, nextNodeType := range forcedIterationOrder {
			nextNode := valueData.SubNodes[nextNodeType]
			if nextNode != nil {
				nextNode.filter()
			}
		}
	}
}

func (n *WhoisNode) filterDBUsingIP() {
	for ip, valueData := range n.Values {
		for hash, ip2 := range db.HashToIP {
			if ip == ip2.Value {
				valueData.AddChildKey(n, "_id", hash, ip2.Timestamp)
			}
		}
		nodenames, ok := db.IPToNodeNames[ip]
		if ok {
			for _, nodename := range nodenames {
				if isSharedName(nodename.Value) {
					continue
				}
				valueData.AddChildKey(n, "nodename", nodename.Value, nodename.Timestamp)
			}
		}
	}
}

func (n *WhoisNode) FilterDBUsingUUID() {
	for uuid, valueData := range n.Values {
		// Every replica set has a member 0. Following a bare number from another
		// node would connect servers that have nothing in common.
		if n.parentNode != nil && isDigits(uuid) {
			continue
		}
		keys := []string{uuid}
		if isDigits(uuid) {
			keys = HashesForMemberID(uuid)
		}
		for _, key := range keys {
			for _, nodename := range db.HashToNodeNames[key] {
				valueData.AddChildKey(n, "nodename", nodename.Value, nodename.Timestamp)
			}
			if ip, ok := db.HashToIP[key]; ok {
				valueData.AddChildKey(n, "ip", ip.Value, ip.Timestamp)
			}
		}
	}
}

func (n *WhoisNode) filterDBUsingHostPort() {
	for hostport, valueData := range n.Values {
		if name := GetNodeNameFromHostPort(hostport, time.Now()); name != "" {
			valueData.AddChildKey(n, "nodename", name, time.Now())
		}
	}
}

func (n *WhoisNode) FilterDBUsingNodeName() {
	for nodename, valueData := range n.Values {
		if nodename == "unspecified" || isSharedName(nodename) {
			continue
		}
		for _, hostport := range db.NodeNameToHostPorts[nodename] {
			valueData.AddChildKey(n, "hostport", hostport.Value, hostport.Timestamp)
		}
		for _, rs := range db.NodeNameToRSNames[nodename] {
			valueData.AddChildKey(n, "replicaset", rs.Value, rs.Timestamp)
		}
		for uuid, nodenames2 := range db.HashToNodeNames {
			if HashIsShared(uuid) {
				continue
			}
			for _, nodename2 := range nodenames2 {
				if nodename == nodename2.Value {
					valueData.AddChildKey(n, "_id", uuid, nodename2.Timestamp)
				}
			}
		}
		for ip, nodenames2 := range db.IPToNodeNames {
			for _, nodename2 := range nodenames2 {
				if nodename == nodename2.Value {
					valueData.AddChildKey(n, "ip", ip, nodename2.Timestamp)
				}
			}
		}
	}
}
