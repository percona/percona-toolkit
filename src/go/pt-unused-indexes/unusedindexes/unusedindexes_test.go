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

package unusedindexes

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// fakeProber answers from a map of host:port or host -> Meta; addresses missing from the map fail to connect.
type fakeProber map[string]Meta

func (f fakeProber) Probe(_ context.Context, n Node) (Meta, error) {
	m, ok := f[n.Addr.String()]
	if !ok {
		m, ok = f[n.Addr.Host]
	}
	if !ok {
		return Meta{}, errors.New("connection refused")
	}
	if m.Port == 0 {
		m.Port = n.Addr.Port
	}
	if m.ServerUUID == "" {
		m.ServerUUID = "uuid-" + n.Addr.Host
		m.Hostname = n.Addr.Host
	}
	return m, nil
}

func node(host string) Node { return Node{Alias: host, Addr: Addr{host, 3306}} }

var defaultMethods = Methods{Processlist: true, Hosts: true}

func memberHosts(t Topology) []string {
	var out []string
	for _, m := range t.Members {
		out = append(out, m.Addr.Host)
	}
	return out
}

func resolve(t *testing.T, f fakeProber, pool []Node, methods Methods) Topology {
	t.Helper()
	topo, err := Resolve(context.Background(), node("p"), pool, methods, f)
	if err != nil {
		t.Fatal(err)
	}
	return topo
}

func TestResolveReplicationChain(t *testing.T) {
	f := fakeProber{
		"p":  {ReplicaClients: []string{"r1"}},
		"r1": {ReplicaClients: []string{"r2"}, Sources: []Addr{{"p", 3306}}},
		"r2": {Sources: []Addr{{"r1", 3306}}},
	}
	topo := resolve(t, f, nil, defaultMethods)
	if got := memberHosts(topo); !reflect.DeepEqual(got, []string{"p", "r1", "r2"}) {
		t.Fatalf("members = %v", got)
	}
	if !topo.Members[0].Primary || topo.Members[2].Reason != "replica of r1:3306 (processlist)" {
		t.Fatalf("roles: %+v", topo.Members)
	}
}

func TestResolveCircularReplication(t *testing.T) {
	f := fakeProber{
		"p": {ReplicaClients: []string{"q"}, Sources: []Addr{{"q", 3306}}},
		"q": {ReplicaClients: []string{"p"}, Sources: []Addr{{"p", 3306}}},
	}
	topo := resolve(t, f, nil, defaultMethods)
	if got := memberHosts(topo); !reflect.DeepEqual(got, []string{"p", "q"}) {
		t.Fatalf("members = %v", got)
	}
}

func TestResolveGalera(t *testing.T) {
	peers := []Addr{{"p", 3306}, {"n2", 3306}, {"n3", 3306}}
	f := fakeProber{
		"p":  {ClusterName: "pxc", ClusterAddresses: peers},
		"n2": {ClusterName: "pxc", ClusterAddresses: peers},
		"n3": {ClusterName: "pxc", ClusterAddresses: peers, ReplicaClients: []string{"async"}},
		// An async replica of a cluster node is part of the topology too.
		"async": {Sources: []Addr{{"n3", 3306}}},
	}
	topo := resolve(t, f, nil, defaultMethods)
	if got := memberHosts(topo); !reflect.DeepEqual(got, []string{"p", "n2", "n3", "async"}) {
		t.Fatalf("members = %v", got)
	}
}

func TestResolveInventoryLinking(t *testing.T) {
	f := fakeProber{
		"p":     {},
		"a":     {Sources: []Addr{{"p", 3306}}},
		"b":     {Sources: []Addr{{"a", 3306}}},
		"other": {Sources: []Addr{{"elsewhere", 3306}}},
		"peer":  {ClusterName: "c1"},
		"peer2": {ClusterName: "c1"},
	}
	// b comes before a in the pool: linking must repeat until nothing changes.
	pool := []Node{node("b"), node("other"), node("a"), node("dead"), node("peer")}
	topo := resolve(t, f, pool, Methods{})
	if got := memberHosts(topo); !reflect.DeepEqual(got, []string{"p", "a", "b"}) {
		t.Fatalf("members = %v", got)
	}
	if len(topo.Excluded) != 2 || topo.Excluded[0].Alias != "other" || topo.Excluded[1].Alias != "peer" {
		t.Fatalf("excluded = %+v", topo.Excluded)
	}
	if len(topo.Failures) != 1 || topo.Failures[0].Alias != "dead" || topo.Failures[0].Required {
		t.Fatalf("failures = %+v", topo.Failures)
	}
	if len(topo.Required()) != 0 {
		t.Fatal("an unreachable inventory node must not be required")
	}
}

func TestResolveInventoryLinksGaleraPeerOfMember(t *testing.T) {
	f := fakeProber{"p": {ClusterName: "c1"}, "peer": {ClusterName: "c1"}}
	topo := resolve(t, f, []Node{node("peer")}, Methods{None: true})
	if got := memberHosts(topo); !reflect.DeepEqual(got, []string{"p", "peer"}) {
		t.Fatalf("members = %v", got)
	}
}

func TestResolveDiscoveredNodeFailureIsRequired(t *testing.T) {
	// A replica listed by SHOW REPLICAS (or a Galera peer, or an Aurora instance) that cannot be reached.
	f := fakeProber{"p": {Replicas: []Addr{{"gone", 3306}}}}
	topo := resolve(t, f, nil, defaultMethods)
	req := topo.Required()
	if len(req) != 1 || req[0].Addr.Host != "gone" || !strings.Contains(req[0].Reason, "replica of p") {
		t.Fatalf("required failures = %+v", req)
	}
}

func TestResolvePrimaryFailure(t *testing.T) {
	if _, err := Resolve(context.Background(), node("p"), nil, defaultMethods, fakeProber{}); err == nil ||
		!strings.Contains(err.Error(), "cannot connect to the primary") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveSameServerTwoAddresses(t *testing.T) {
	same := Meta{ServerUUID: "u1", Hostname: "db1", Port: 3306, Sources: []Addr{{"p", 3306}}}
	f := fakeProber{"p": {ReplicaClients: []string{"r"}}, "r": same, "r-alias": same}
	f["p"] = Meta{ReplicaClients: []string{"r"}, Replicas: nil}
	topo := resolve(t, f, []Node{node("r-alias")}, defaultMethods)
	if got := memberHosts(topo); !reflect.DeepEqual(got, []string{"p", "r"}) {
		t.Fatalf("members = %v", got)
	}
	if len(topo.Excluded) != 0 {
		t.Fatalf("the second address of a member is not excluded: %+v", topo.Excluded)
	}
}

func TestResolveClonedUUIDsAreDifferentServers(t *testing.T) {
	f := fakeProber{
		"p":  {ReplicaClients: []string{"r1", "r2"}},
		"r1": {ServerUUID: "cloned", Hostname: "host1", Port: 3306, Sources: []Addr{{"p", 3306}}},
		"r2": {ServerUUID: "cloned", Hostname: "host2", Port: 3306, Sources: []Addr{{"p", 3306}}},
	}
	if got := memberHosts(resolve(t, f, nil, defaultMethods)); !reflect.DeepEqual(got, []string{"p", "r1", "r2"}) {
		t.Fatalf("members = %v", got)
	}
}

func TestResolveReplicaDiscovery(t *testing.T) {
	src := []Addr{{"p", 3306}}
	// SHOW REPLICAS gives the port of a replica that does not use its source's port.
	f := fakeProber{
		"p":       {ReplicaClients: []string{"h1"}, DumpThreads: 1, Replicas: []Addr{{"h1", 3307}}},
		"h1:3307": {Sources: src, ServerUUID: "r", Hostname: "h1", Port: 3307},
		"h1:3306": {ServerUUID: "unrelated", Hostname: "h1", Port: 3306}, // another server on the guessed port
	}
	topo := resolve(t, f, nil, defaultMethods)
	if len(topo.Members) != 2 || topo.Members[1].Addr.Port != 3307 || len(topo.Gaps) != 0 {
		t.Fatalf("members = %+v gaps = %v", topo.Members, topo.Gaps)
	}

	// Without report_host, the guessed address is not the replica: the dump thread count shows the gap.
	f["p"] = Meta{ReplicaClients: []string{"h1"}, DumpThreads: 1}
	topo = resolve(t, f, nil, defaultMethods)
	if len(topo.Members) != 1 || len(topo.Gaps) != 1 || !strings.Contains(topo.Gaps[0], "only 0 replicas were found; connected from: h1") {
		t.Fatalf("members = %+v gaps = %v", topo.Members, topo.Gaps)
	}
	// The inventory fills the gap.
	topo = resolve(t, f, []Node{{Alias: "h1-3307", Addr: Addr{"h1", 3307}}}, defaultMethods)
	if len(topo.Members) != 2 || len(topo.Gaps) != 0 {
		t.Fatalf("with inventory: members = %+v gaps = %v", topo.Members, topo.Gaps)
	}
	// An unreachable guessed address is a gap too, not a failure.
	f = fakeProber{"p": {ReplicaClients: []string{"debezium"}, DumpThreads: 1}}
	topo = resolve(t, f, nil, defaultMethods)
	if len(topo.Gaps) != 1 || len(topo.Failures) != 0 {
		t.Fatalf("gaps = %v failures = %+v", topo.Gaps, topo.Failures)
	}
	// hosts only: no count check.
	if topo = resolve(t, f, nil, Methods{Hosts: true}); len(topo.Gaps) != 0 {
		t.Fatalf("hosts only: gaps = %v", topo.Gaps)
	}
	// none: no discovery.
	f = fakeProber{"p": {ReplicaClients: []string{"r"}, DumpThreads: 1}, "r": {Sources: src}}
	if topo = resolve(t, f, nil, Methods{None: true, Processlist: true}); len(topo.Members) != 1 || len(topo.Gaps) != 0 {
		t.Fatalf("none: %+v %v", topo.Members, topo.Gaps)
	}
	// Two replicas behind one host: both connections are counted.
	f = fakeProber{
		"p":      {ReplicaClients: []string{"h"}, DumpThreads: 2, Replicas: []Addr{{"h", 3307}, {"h", 3308}}},
		"h:3307": {Sources: src, ServerUUID: "a", Port: 3307},
		"h:3308": {Sources: src, ServerUUID: "b", Port: 3308},
	}
	if topo = resolve(t, f, nil, defaultMethods); len(topo.Members) != 3 || len(topo.Gaps) != 0 {
		t.Fatalf("two on one host: %+v %v", topo.Members, topo.Gaps)
	}
}

func TestResolveExplicitNodes(t *testing.T) {
	f := fakeProber{"p": {ReplicaClients: []string{"ignored"}}, "x": {}}
	topo := resolve(t, f, nil, Methods{None: true, Explicit: []Node{node("x"), node("y")}})
	if got := memberHosts(topo); !reflect.DeepEqual(got, []string{"p", "x"}) {
		t.Fatalf("members = %v", got)
	}
	if req := topo.Required(); len(req) != 1 || req[0].Alias != "y" {
		t.Fatalf("an unreachable listed node is required: %+v", req)
	}
}

func TestResolveAurora(t *testing.T) {
	writer := "mycluster.cluster-abc123.us-east-1.rds.amazonaws.com"
	ids := []string{"inst-1", "inst-2"}
	f := fakeProber{
		writer: {Aurora: true, AuroraIDs: ids, ServerUUID: "w", Hostname: "ip-1"},
		"inst-1.abc123.us-east-1.rds.amazonaws.com": {Aurora: true, AuroraIDs: ids, ServerUUID: "w", Hostname: "ip-1"},
		"inst-2.abc123.us-east-1.rds.amazonaws.com": {Aurora: true, AuroraIDs: ids, ServerUUID: "r", Hostname: "ip-2"},
	}
	topo, err := Resolve(context.Background(), Node{Alias: "aurora", Addr: Addr{writer, 3306}}, nil, defaultMethods, f)
	if err != nil {
		t.Fatal(err)
	}
	if len(topo.Members) != 2 || topo.Members[1].Alias != "inst-2" || len(topo.Notes) != 1 {
		t.Fatalf("members = %+v notes = %v", topo.Members, topo.Notes)
	}
}

func TestAuroraInventoryPrefix(t *testing.T) {
	// The Python tool's convention: reader aliases start with the writer's alias.
	f := fakeProber{"w": {Aurora: true}, "r": {}}
	pool := []Node{{Alias: "aurora-reader-1", Addr: Addr{"r", 3306}}}
	topo, err := Resolve(context.Background(), Node{Alias: "aurora", Addr: Addr{"w", 3306}}, pool, Methods{None: true}, f)
	if err != nil {
		t.Fatal(err)
	}
	if got := memberHosts(topo); !reflect.DeepEqual(got, []string{"w", "r"}) {
		t.Fatalf("members = %v", got)
	}
}

func TestAuroraInstanceEndpoint(t *testing.T) {
	for host, want := range map[string]string{
		"c.cluster-abc.eu-west-1.rds.amazonaws.com":     "i.abc.eu-west-1.rds.amazonaws.com",
		"c.cluster-ro-abc.eu-west-1.rds.amazonaws.com":  "i.abc.eu-west-1.rds.amazonaws.com",
		"other.abc.eu-west-1.rds.amazonaws.com":         "i.abc.eu-west-1.rds.amazonaws.com",
		"c.cluster-abc.cn-north-1.rds.amazonaws.com.cn": "i.abc.cn-north-1.rds.amazonaws.com.cn",
		"10.0.0.1":       "",
		"db.example.com": "",
	} {
		if got := auroraInstanceEndpoint(host, "i"); got != want {
			t.Errorf("%s: got %q, want %q", host, got, want)
		}
	}
}

func TestParseHostPort(t *testing.T) {
	cases := map[string]Addr{"10.0.0.1:3307": {"10.0.0.1", 3307}, "[::1]:3306": {"::1", 3306}, "db": {"db", 3306}}
	for in, want := range cases {
		if got, ok := parseHostPort(in, 3306); !ok || got != want {
			t.Errorf("%s: got %v %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "AUTO", ":3306", "h:x"} {
		if _, ok := parseHostPort(in, 3306); ok {
			t.Errorf("%q should be rejected", in)
		}
	}
}

func set(keys ...Key) map[Key]bool {
	m := map[Key]bool{}
	for _, k := range keys {
		m[k] = true
	}
	return m
}

func TestIntersect(t *testing.T) {
	a, b, c := Key{"db", "t", "a"}, Key{"db", "t", "b"}, Key{"db", "s", "c"}
	got := Intersect([]map[Key]bool{set(a, b, c), set(b, c), set(c, b, a)})
	if !reflect.DeepEqual(got, []Key{c, b}) {
		t.Fatalf("got %v", got)
	}
	if Intersect(nil) != nil || len(Intersect([]map[Key]bool{set(a), set()})) != 0 {
		t.Fatal("empty intersections")
	}
}

func TestFilter(t *testing.T) {
	keys := []Key{{"app", "users", "i"}, {"app", "orders", "i"}, {"log", "users", "i"}, {"mysql", "user", "i"}}
	cases := []struct {
		f    Filter
		want []string
	}{
		{Filter{}, []string{"app.orders", "app.users", "log.users"}},
		{Filter{Databases: []string{"APP"}}, []string{"app.orders", "app.users"}},
		{Filter{IgnoreDatabases: []string{"log"}}, []string{"app.orders", "app.users"}},
		{Filter{Tables: []string{"users"}}, []string{"app.users", "log.users"}},
		{Filter{Tables: []string{"log.users"}}, []string{"log.users"}},
		{Filter{IgnoreTables: []string{"app.users", "orders"}}, []string{"log.users"}},
	}
	for i, c := range cases {
		var got []string
		for k := range c.f.Apply(set(keys...)) {
			got = append(got, k.Schema+"."+k.Table)
		}
		sort.Strings(got)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("case %d: got %v, want %v", i, got, c.want)
		}
	}
}

func TestDDL(t *testing.T) {
	idx := []Index{
		{Key: Key{"db", "t", "i1"}, Columns: []string{"`a`", "`b`(10) DESC"}, Visible: true},
		{Key: Key{"db", "t", "hidden"}, Columns: []string{"`c`"}, Visible: false},
		{Key: Key{"db", "t", "ft"}, Columns: []string{"`d`"}, Type: "FULLTEXT", Visible: true},
		{Key: Key{"db", "t", "gone"}, Missing: true},
	}
	st, err := DDL(idx, ActionInvisible, "mysql", "8.0.36")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"ALTER TABLE `db`.`t` ALTER INDEX `i1` INVISIBLE;"}; !reflect.DeepEqual(st[0].Apply, want) {
		t.Errorf("apply = %v", st[0].Apply)
	}
	if want := []string{"ALTER TABLE `db`.`t` ALTER INDEX `i1` VISIBLE;"}; !reflect.DeepEqual(st[0].Undo, want) {
		t.Errorf("undo = %v", st[0].Undo)
	}
	if len(st[1].Apply) != 0 || st[1].Note != "already invisible" || st[3].Note != "no longer exists on the primary" {
		t.Errorf("notes: %+v / %+v", st[1], st[3])
	}

	st, _ = DDL(idx, ActionDrop, "mysql", "8.4.0")
	if st[0].Apply[0] != "ALTER TABLE `db`.`t` DROP INDEX `i1`;" ||
		st[0].Undo[0] != "ALTER TABLE `db`.`t` ADD INDEX `i1` (`a`, `b`(10) DESC);" ||
		st[1].Undo[0] != "ALTER TABLE `db`.`t` ADD INDEX `hidden` (`c`) INVISIBLE;" ||
		st[2].Undo[0] != "ALTER TABLE `db`.`t` ADD FULLTEXT INDEX `ft` (`d`);" {
		t.Errorf("drop: %+v", st[:3])
	}

	st, _ = DDL(idx[:1], ActionBoth, "mariadb", "10.11.6-MariaDB")
	want := []string{"ALTER TABLE `db`.`t` ALTER INDEX `i1` IGNORED;", "ALTER TABLE `db`.`t` DROP INDEX `i1`;"}
	undo := []string{"ALTER TABLE `db`.`t` ADD INDEX `i1` (`a`, `b`(10) DESC) IGNORED;", "ALTER TABLE `db`.`t` ALTER INDEX `i1` NOT IGNORED;"}
	if !reflect.DeepEqual(st[0].Apply, want) || !reflect.DeepEqual(st[0].Undo, undo) {
		t.Errorf("both/mariadb: %+v", st[0])
	}

	if _, err := DDL(idx, ActionInvisible, "mysql", "5.7.44-log"); err == nil || !strings.Contains(err.Error(), "--action drop") {
		t.Errorf("5.7 invisible: %v", err)
	}
	if _, err := DDL(idx, ActionInvisible, "mariadb", "10.5.2-MariaDB"); err == nil {
		t.Error("MariaDB 10.5 has no ignored indexes")
	}
	if _, err := DDL(idx, ActionDrop, "mysql", "5.7.44"); err != nil {
		t.Errorf("5.7 drop: %v", err)
	}
	if st, _ := DDL([]Index{{Key: Key{"d`b", "t", "i"}, Visible: true}}, ActionInvisible, "mysql", ""); st[0].Apply[0] != "ALTER TABLE `d``b`.`t` ALTER INDEX `i` INVISIBLE;" {
		t.Errorf("quoting: %v", st[0].Apply)
	}
}

func TestKeyPart(t *testing.T) {
	cases := []struct {
		row  map[string]string
		want string
	}{
		{map[string]string{"column_name": "a", "collation": "A"}, "`a`"},
		{map[string]string{"column_name": "a", "sub_part": "10"}, "`a`(10)"},
		{map[string]string{"column_name": "a", "collation": "D"}, "`a` DESC"},
		{map[string]string{"expression": "lower(`e`)"}, "(lower(`e`))"},
	}
	for _, c := range cases {
		if got := keyPart(c.row); got != c.want {
			t.Errorf("%v: got %q, want %q", c.row, got, c.want)
		}
	}
}

func TestFlavorAndVersion(t *testing.T) {
	if (Meta{Version: "10.6.12-MariaDB-log"}).Flavor() != "mariadb" || (Meta{Version: "8.0.36-28", VersionComment: "Percona Server"}).Flavor() != "mysql" {
		t.Error("flavor")
	}
	for v, want := range map[string]bool{"8.0.36": true, "9.7.1": true, "5.7.44-log": false, "": true} {
		if got := supportsInvisible("mysql", v); got != want {
			t.Errorf("mysql %q: %v", v, got)
		}
	}
	if !supportsInvisible("mariadb", "11.4.2-MariaDB") || supportsInvisible("mariadb", "10.4.30-MariaDB") {
		t.Error("mariadb versions")
	}
}
