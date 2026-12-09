// This program is copyright 2026 Percona LLC and/or its affiliates.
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

// Package unusedindexes finds indexes that are unused on every server of a MySQL topology: the primary, its
// replicas (followed down chains and circular replication), Galera / Percona XtraDB Cluster peers and Aurora
// instances.
package unusedindexes

import (
	"context"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
)

// Addr is a server address.
type Addr struct {
	Host string
	Port int
}

func (a Addr) String() string { return net.JoinHostPort(a.Host, strconv.Itoa(a.Port)) }

func (a Addr) key() string { return strings.ToLower(a.String()) }

// Node is a server to check. DSN, when set, holds the full connection DSN for the prober (from --recursion-method
// dsn=...); otherwise the prober connects to Addr with the primary's credentials.
type Node struct {
	Alias string
	Addr  Addr
	DSN   string
}

// Label is the alias, followed by the address when they differ.
func (n Node) Label() string {
	if n.Alias == "" || n.Alias == n.Addr.String() {
		return n.Addr.String()
	}
	return n.Alias + " (" + n.Addr.String() + ")"
}

// Meta is what a probe learns about a server.
type Meta struct {
	ServerUUID, Hostname, ReportHost, Version, VersionComment string
	ServerID                                                  int64
	Port                                                      int
	Uptime                                                    int64    // seconds
	Sources                                                   []Addr   // replication sources, from SHOW REPLICA STATUS (every channel)
	Replicas                                                  []Addr   // from SHOW REPLICAS / SHOW SLAVE HOSTS (needs report_host)
	ReplicaClients                                            []string // hosts of Binlog Dump threads in SHOW PROCESSLIST
	DumpThreads                                               int      // number of Binlog Dump threads (-1: unknown)
	ClusterName                                               string   // Galera / PXC wsrep_cluster_name
	ClusterAddresses                                          []Addr   // Galera / PXC wsrep_incoming_addresses
	Aurora                                                    bool
	AuroraIDs                                                 []string // information_schema.replica_host_status SERVER_ID
}

// Flavor is "mysql" or "mariadb".
func (m Meta) Flavor() string {
	if strings.Contains(strings.ToLower(m.Version+" "+m.VersionComment), "mariadb") {
		return "mariadb"
	}
	return "mysql"
}

// identity tells servers apart when two addresses reach the same one. The UUID alone is not enough: servers
// cloned from a backup can share it.
func (m Meta) identity(a Addr) string {
	if m.ServerUUID == "" {
		return "addr:" + a.key()
	}
	return strings.ToLower(m.ServerUUID + "|" + m.Hostname + "|" + strconv.Itoa(m.Port))
}

// Prober connects to a node and reads its Meta.
type Prober interface {
	Probe(ctx context.Context, n Node) (Meta, error)
}

// Methods are the ways to find replicas, as in pt-table-checksum --recursion-method.
type Methods struct {
	// Processlist follows the hosts of the Binlog Dump threads, and checks every one was found.
	Processlist bool
	// Hosts follows SHOW REPLICAS (replicas that set report_host).
	Hosts bool
	// Explicit nodes (from a dsn= table) are all part of the topology.
	Explicit []Node
	// None turns off automatic discovery (replicas, Galera peers, Aurora instances); explicit and inventory nodes
	// are still used.
	None bool
}

// Member is a server in the topology.
type Member struct {
	Node
	Meta
	Primary bool
	Reason  string // how it was found
}

// Failure is a node that could not be probed.
type Failure struct {
	Node
	Reason string
	Err    error
	// Required failures were found through the topology itself, so they belong to it: checking without them is
	// unsafe. Unreachable inventory nodes are not required: they may belong to another topology.
	Required bool
}

// Topology is the result of Resolve.
type Topology struct {
	Members  []Member
	Failures []Failure
	Excluded []Node // inventory nodes that answered but are not in this primary's topology
	Notes    []string
	// Gaps are servers with more replicas connected than were found. Like a required failure, a gap makes the
	// check unsafe: an index may be in use on the missing replica.
	Gaps []string
}

// Required returns the failures that make the check unsafe.
func (t Topology) Required() []Failure {
	var out []Failure
	for _, f := range t.Failures {
		if f.Required {
			out = append(out, f)
		}
	}
	return out
}

type candidate struct {
	node   Node
	reason string
	// guessedFrom is set for a processlist host: its port is a guess (the parent's), so the server counts only
	// if it replicates from the parent.
	guessedFrom *Member
}

type resolver struct {
	ctx      context.Context
	prober   Prober
	methods  Methods
	probed   map[string]probeResult
	topo     Topology
	ids      map[string]string // identity -> member label
	inTopo   map[string]bool   // addr keys of members and required failures
	resolved map[string][]string
}

type probeResult struct {
	meta Meta
	err  error
}

func (r *resolver) probe(n Node) (Meta, error) {
	k := n.Addr.key()
	if n.DSN != "" {
		k = "dsn:" + n.DSN
	}
	if p, ok := r.probed[k]; ok {
		return p.meta, p.err
	}
	m, err := r.prober.Probe(r.ctx, n)
	r.probed[k] = probeResult{m, err}
	return m, err
}

// Resolve finds every server in the primary's topology. It starts at the primary, follows its replicas, cluster
// peers and Aurora instances, and adds every pool node (inventory, --replicas) that replicates from a member or
// shares its Galera cluster or Aurora cluster. Only a failure of the primary is an error.
func Resolve(ctx context.Context, primary Node, pool []Node, methods Methods, prober Prober) (Topology, error) {
	r := &resolver{ctx: ctx, prober: prober, methods: methods, probed: map[string]probeResult{},
		ids: map[string]string{}, inTopo: map[string]bool{}, resolved: map[string][]string{}}
	meta, err := r.probe(primary)
	if err != nil {
		return r.topo, fmt.Errorf("cannot connect to the primary %s: %w", primary.Label(), err)
	}
	queue := []candidate{}
	r.add(Member{Node: primary, Meta: meta, Primary: true, Reason: "primary"}, &queue)
	for _, n := range methods.Explicit {
		queue = append(queue, candidate{node: n, reason: "listed in the DSN table"})
	}
	for {
		for len(queue) > 0 {
			c := queue[0]
			queue = queue[1:]
			r.visit(c, &queue)
		}
		// Link pool nodes to the members found so far; a new member can link further pool nodes.
		for _, n := range pool {
			if r.inTopo[n.Addr.key()] {
				continue
			}
			m, err := r.probe(n)
			if err != nil {
				continue
			}
			if reason := r.link(n, m); reason != "" {
				queue = append(queue, candidate{node: n, reason: reason})
			}
		}
		if len(queue) == 0 {
			break
		}
	}
	// Report the pool nodes left out.
	for _, n := range pool {
		if r.inTopo[n.Addr.key()] {
			continue
		}
		m, err := r.probe(n)
		switch {
		case err != nil:
			r.topo.Failures = append(r.topo.Failures, Failure{Node: n, Reason: "inventory", Err: err})
		case r.ids[m.identity(n.Addr)] != "":
			r.inTopo[n.Addr.key()] = true // another address of a member
		default:
			r.topo.Excluded = append(r.topo.Excluded, n)
		}
	}
	if methods.Processlist && !methods.None {
		r.checkReplicaCount()
	}
	return r.topo, nil
}

// checkReplicaCount compares the Binlog Dump threads of every member with the members that replicate from it. A
// processlist host has no port, so a replica on another port than its source, or behind a proxy, is found only
// through SHOW REPLICAS (report_host) or the inventory; when it is not, this reports the gap.
func (r *resolver) checkReplicaCount() {
	for _, mem := range r.topo.Members {
		if mem.DumpThreads <= 0 {
			continue
		}
		found := 0
		for _, other := range r.topo.Members {
			for _, s := range other.Sources {
				if r.sameServer(s, mem) {
					found++
					break
				}
			}
		}
		if found < mem.DumpThreads {
			r.topo.Gaps = append(r.topo.Gaps, fmt.Sprintf("%s has %d Binlog Dump %s (replicas or binlog readers) but only "+
				"%d %s found; connected from: %s", mem.Label(), mem.DumpThreads, plural(mem.DumpThreads, "connection", "connections"),
				found, plural(found, "replica was", "replicas were"), strings.Join(mem.ReplicaClients, ", ")))
		}
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func (r *resolver) visit(c candidate, queue *[]candidate) {
	k := c.node.Addr.key()
	if r.inTopo[k] {
		return
	}
	m, err := r.probe(c.node)
	if c.guessedFrom != nil {
		// Not a member unless it is a replica of the parent; a miss shows up in checkReplicaCount instead.
		if err != nil || !r.replicates(m, *c.guessedFrom) {
			return
		}
	}
	if err != nil {
		r.inTopo[k] = true
		r.topo.Failures = append(r.topo.Failures, Failure{Node: c.node, Reason: c.reason, Err: err, Required: true})
		return
	}
	r.add(Member{Node: c.node, Meta: m, Reason: c.reason}, queue)
}

// add records a member and queues the servers it points to.
func (r *resolver) add(mem Member, queue *[]candidate) {
	r.inTopo[mem.Addr.key()] = true
	id := mem.identity(mem.Addr)
	if first, ok := r.ids[id]; ok {
		r.topo.Notes = append(r.topo.Notes, fmt.Sprintf("%s is the same server as %s; checked once", mem.Label(), first))
		return
	}
	r.ids[id] = mem.Label()
	r.topo.Members = append(r.topo.Members, mem)
	if r.methods.None {
		return
	}
	name := mem.Alias
	if name == "" {
		name = mem.Addr.String()
	}
	port := mem.Port
	if port == 0 {
		port = mem.Addr.Port
	}
	if r.methods.Hosts {
		for _, a := range mem.Replicas {
			*queue = append(*queue, candidate{node: Node{Alias: a.String(), Addr: a}, reason: "replica of " + name + " (SHOW REPLICAS)"})
		}
	}
	if r.methods.Processlist {
		parent := mem
		for _, h := range mem.ReplicaClients {
			a := Addr{h, port}
			*queue = append(*queue, candidate{node: Node{Alias: a.String(), Addr: a}, reason: "replica of " + name + " (processlist)",
				guessedFrom: &parent})
		}
	}
	for _, a := range mem.ClusterAddresses {
		*queue = append(*queue, candidate{node: Node{Alias: a.String(), Addr: a}, reason: "Galera/PXC peer of " + name})
	}
	if mem.Aurora {
		for _, id := range mem.AuroraIDs {
			if host := auroraInstanceEndpoint(mem.Addr.Host, id); host != "" {
				a := Addr{host, mem.Addr.Port}
				*queue = append(*queue, candidate{node: Node{Alias: id, Addr: a}, reason: "Aurora instance of " + name})
			}
		}
	}
}

// link tells why pool node n (with meta m) belongs to the topology, or returns "".
func (r *resolver) link(n Node, m Meta) string {
	for _, mem := range r.topo.Members {
		name := mem.Alias
		if name == "" {
			name = mem.Addr.String()
		}
		for _, s := range m.Sources {
			if r.sameServer(s, mem) {
				return "replica of " + name
			}
		}
		if m.ClusterName != "" && m.ClusterName == mem.ClusterName {
			return "Galera/PXC peer of " + name
		}
		if mem.Aurora && auroraMember(n, mem) {
			return "Aurora instance of " + name
		}
	}
	return ""
}

// replicates tells whether a server with meta m replicates from member parent.
func (r *resolver) replicates(m Meta, parent Member) bool {
	for _, s := range m.Sources {
		if r.sameServer(s, parent) {
			return true
		}
	}
	return false
}

// sameServer tells whether a replication source address points at a member.
func (r *resolver) sameServer(src Addr, mem Member) bool {
	port := mem.Port
	if port == 0 {
		port = mem.Addr.Port
	}
	if src.Port != port && src.Port != mem.Addr.Port {
		return false
	}
	host := strings.ToLower(src.Host)
	for _, h := range []string{mem.Addr.Host, mem.Hostname, mem.ReportHost} {
		if h != "" && strings.ToLower(h) == host {
			return true
		}
	}
	srcIPs := r.lookup(src.Host)
	for _, ip := range r.lookup(mem.Addr.Host) {
		for _, s := range srcIPs {
			if ip == s {
				return true
			}
		}
	}
	return false
}

func (r *resolver) lookup(host string) []string {
	if ips, ok := r.resolved[host]; ok {
		return ips
	}
	var ips []string
	if ip := net.ParseIP(host); ip != nil {
		ips = []string{ip.String()}
	} else if addrs, err := net.DefaultResolver.LookupHost(r.ctx, host); err == nil {
		ips = addrs
	}
	r.resolved[host] = ips
	return ips
}

// auroraMember matches an inventory node to an Aurora member: by instance identifier (the alias or the first label
// of the endpoint), or by alias prefix as the Python check_unused_indexes did (aurora, aurora-reader-1, ...).
func auroraMember(n Node, mem Member) bool {
	first := strings.ToLower(strings.SplitN(n.Addr.Host, ".", 2)[0])
	for _, id := range mem.AuroraIDs {
		if strings.EqualFold(id, n.Alias) || strings.EqualFold(id, first) {
			return true
		}
	}
	return n.Alias != "" && mem.Alias != "" && (strings.HasPrefix(n.Alias, mem.Alias) || strings.HasPrefix(mem.Alias, n.Alias))
}

var reAuroraEndpoint = regexp.MustCompile(`(?i)^[^.]+\.(?:cluster-(?:ro-|custom-)?)?([a-z0-9]+\.[a-z0-9-]+\.rds\.amazonaws\.com(?:\.cn)?)$`)

// auroraInstanceEndpoint builds the instance endpoint of Aurora instance id from any endpoint of the same cluster:
// mycluster.cluster-abc123.us-east-1.rds.amazonaws.com -> id.abc123.us-east-1.rds.amazonaws.com.
func auroraInstanceEndpoint(host, id string) string {
	m := reAuroraEndpoint.FindStringSubmatch(host)
	if m == nil || id == "" {
		return ""
	}
	return id + "." + m[1]
}
