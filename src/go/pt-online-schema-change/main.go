package main

/*
CREATE TABLE dsns (
    id INT NOT NULL AUTO_INCREMENT,
    parent_id INT DEFAULT NULL,
    dsn VARCHAR(255) NOT NULL,
    PRIMARY KEY (id)
);

INSERT INTO dsns (dsn) VALUES
('h=mysql-2,P=3306,u=u,p=pwd'),
('h=mysql-3,P=3306,u=u,p=pwd')
*/

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"

	//"math/rand"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"text/template"

	mysql "github.com/go-sql-driver/mysql"
)

var upass string = "u:pwd"

//var upass string = "root:rootpw"

func replicaListFromTable(db *sql.DB) []string {
	rows, err := db.Query("select 1 as id, '' as dsn;")
	if err != nil {
		log.Fatal(err)
	}
	var hosts []string
	for rows.Next() {
		var serverId string
		var dsn string
		if err := rows.Scan(&serverId, &dsn); err != nil {
			log.Fatal(err)
		}
	}

	for _, h := range []string{
		//"127.0.0.1:3307",
		//"127.0.0.1:3308",
	} {
		hosts = append(hosts, fmt.Sprintf("%s@tcp(%s)/s", upass, h))
	}

	return hosts
}
func replicaList(db *sql.DB) []string {
	rows, err := db.Query("show replicas")
	if err != nil {
		log.Fatal(err)
	}
	var hosts []string
	for rows.Next() {
		var serverId string
		var host string
		var port string
		var sourceId string
		var replicaUUID string
		if err := rows.Scan(&serverId, &host, &port, &sourceId, &replicaUUID); err != nil {
			log.Fatal(err)
		}
		// todo: replace with self-config for connection
		c := mysql.NewConfig()
		c.Apply(func(cc *mysql.Config) error {
			cc.Addr = fmt.Sprintf("%s:%s", host, port)
			return nil
		})
		c.Apply(func(cc *mysql.Config) error {
			cc.DBName = "mysql"
			return nil
		})
		c.Apply(func(cc *mysql.Config) error {
			cc.User = "root"
			cc.Passwd = "rootpw"
			return nil
		})
		hosts = append(hosts, c.FormatDSN())
		replicas := make(chan string)
		go func(dsn string) {
			defer close(replicas)
			childrenDb, err := sql.Open("mysql", dsn)
			if err != nil {
				panic(err)
			}
			defer childrenDb.Close()
			for _, replica := range replicaList(childrenDb) {
				replicas <- replica
			}
		}(c.FormatDSN())
		for replica := range replicas {
			hosts = append(hosts, replica)
		}
	}
	return hosts
}

type healthy struct {
	name    string
	status  string
	message string
}

type host struct {
	dsns string
	db   *sql.DB
}

type HealthChecker struct {
	db        *sql.DB
	host      string
	threshold int64
	value     int64
}

func (hc *HealthChecker) Check() healthy {
	rows, err := hc.db.Query("SELECT epoch FROM ptosc.monitoring")
	if err != nil {
		log.Fatal(err)
	}

	defer rows.Close()

	for rows.Next() {
		var epoch int64
		if err := rows.Scan(&epoch); err != nil {
			log.Fatal(err)
		}
		//fmt.Printf("%s lag %d\n", dsn, time.Now().UnixMilli()- epoch)
		lag := time.Now().UnixMilli() - epoch
		hc.value = lag
		if hc.value > hc.threshold {
			return healthy{hc.host, "not ok", fmt.Sprintf("lag %d", time.Now().UnixMilli()-epoch)}
		} else {
			return healthy{hc.host, "ok", ""}
		}
	}
	return healthy{hc.host, "not ok", "no nows from lag"}
}
func (hc *HealthChecker) OldCheck() healthy {
	rows, err := hc.db.Query("show replica status")
	if err != nil {
		log.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		log.Fatal(err)
	}
	values := make([]any, len(cols))
	valuesReal := make([]any, len(cols))
	for i := range cols {
		values[i] = &valuesReal[i]
	}

	if !rows.Next() {
		return healthy{hc.host, "not ok", "no nows from lag"}
	}
	if err := rows.Scan(values...); err != nil {
		log.Fatal(err)
	}
	hc.value = int64(1000 * valuesReal[32].(uint64))
	if hc.value > hc.threshold {
		return healthy{hc.host, "not ok", fmt.Sprintf("lag %d", hc.value)}
	} else {
		return healthy{hc.host, "ok", ""}
	}
}

func lagHeartbeat(ctx context.Context, db *sql.DB, f int64) {
	ticker := time.NewTicker(time.Duration(f) * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			// todo: it might conflict with several OSCs running on same server
			milliseconds := time.Now().UnixMilli() // use runner time, not server time
			_, err := db.Exec("UPDATE ptosc.monitoring SET epoch = ?", milliseconds)
			if err != nil {
				log.Fatal(err)
				continue
			}
			//i, err := r.RowsAffected()
			//fmt.Printf("rows affected %d\n", i)
		case <-ctx.Done():
			return
		}
	}
}

func findTargetTableName(source string) string {
	return fmt.Sprintf("_ptosc_%s", source)
}

func shadowTable(db *sql.DB, source, target string) error {
	// todo: create from current table structure + DDL as creating with 'like' cause issues with constraints
	_, err := db.Exec(fmt.Sprintf("CREATE TABLE %s LIKE %s", source, target))
	return err
}

func alterShadowTable(db *sql.DB, source, target, ddl string) error {
	targetDDL := strings.ReplaceAll(ddl, source, target)
	fmt.Printf("Modifying table %s\n", targetDDL)
	_, err := db.Exec(targetDDL)
	return err
}

var instrigger string = `
CREATE TRIGGER {{q .Schema}}.{{q .Name}}
AFTER INSERT ON {{q .Schema}}.{{q .OTable.Name}}
FOR EACH ROW
BEGIN
    DECLARE CONTINUE HANDLER FOR 1146 BEGIN END;

    REPLACE INTO {{q .Schema}}.{{q .NTable.Name}}
        ({{range $i, $col := .Fields}}{{if $i}}, {{end}}{{q $col.Name}}{{ end }})
    VALUES
         ({{range  $i, $col := .Fields}}{{if $i}}, {{end}}NEW.{{q $col.Name}}{{ end }});
END;
`

var deltrigger string = `
CREATE TRIGGER {{q .Schema}}.{{q .Name}}
AFTER DELETE ON {{q .Schema}}.{{q .OTable.Name}}
FOR EACH ROW
BEGIN
    DECLARE CONTINUE HANDLER FOR 1146 BEGIN END;

    DELETE IGNORE FROM {{q .Schema}}.{{q .NTable.Name}}
    WHERE {{ range $i, $col := .SelectionFields }}{{if $i}} AND {{end}}{{q $.Schema}}.{{q $.NTable.Name}}.{{q $col.Name}} <=> OLD.{{q $col.Name}}{{end}};
END;
`

// AND {{ range $i, $col := .SelectionFields }}{{if $i}} AND {{end}} {{q .NTable.Name}}.{{q $col.Name}} <=> OLD.{{q $col.Name}} {{end}};
var updtrigger string = `
CREATE TRIGGER {{q .Schema}}.{{q .Name}}
AFTER UPDATE ON {{q .Schema}}.{{q .OTable.Name}}
FOR EACH ROW
BEGIN
    DECLARE CONTINUE HANDLER FOR 1146 BEGIN END;

    DELETE IGNORE FROM {{q .Schema}}.{{q .NTable.Name}}
    WHERE !({{ range $i, $col := .SelectionFields }}{{if $i}} AND {{end}}OLD.{{q $col.Name}} <=> NEW.{{q $col.Name}}{{end}})
        AND {{ range $i, $col := .SelectionFields }}{{if $i}} AND {{end}}{{q $.Schema}}.{{q $.NTable.Name}}.{{q $col.Name}} <=> OLD.{{q $col.Name}}{{end}};

    REPLACE INTO {{q .Schema}}.{{q .NTable.Name}}
        ({{range $i, $col := .Fields}}{{if $i}}, {{end}}{{q $col.Name}}{{ end }})
    VALUES
         ({{range  $i, $col := .Fields}}{{if $i}}, {{end}}NEW.{{q $col.Name}}{{ end }});
END;
`

func quote(f string) string {
	raw := strings.Trim(f, "`")
	return fmt.Sprintf("`%s`", raw)
}
func unquote(f string) string {
	return strings.Trim(f, "`")
}

func buildTrigger(schema, name string, o, n Table, tt string, triggerKey Index) (string, error) {
	var triggerFields []Field
	for _, f := range triggerKey.Fields {
		triggerFields = append(triggerFields, f)
	}
	t, err := template.New("trigger").
		Funcs(template.FuncMap{
			"q": quote,
		}).
		Parse(tt)
	if err != nil {
		return "", err
	}

	//todo: map renamed fields as valid field common fields
	fs := map[string]bool{}
	for _, f := range o.Fields {
		fs[f.Name] = false
	}

	for _, f := range n.Fields {
		if _, ok := fs[f.Name]; ok {
			fs[f.Name] = true
		}
	}
	var common []Field
	for k, v := range fs {
		if v {
			common = append(common, Field{Name: k})
		}
	}

	data := struct {
		Name            string
		OTable          Table
		NTable          Table
		Fields          []Field
		SelectionFields []Field
		Schema          string
	}{
		Name:            name,
		OTable:          o,
		NTable:          n,
		Fields:          common,
		SelectionFields: triggerFields,
		Schema:          schema,
	}

	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		return "", err
	}

	return buf.String(), nil
}

/*
CREATE TABLE `user` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `name` varchar(200) DEFAULT NULL,
  `email` varchar(200) DEFAULT NULL,
  `dropc` int DEFAULT NULL,
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
*/

func selectKey(indexes []Index, ot Table) (Index, error) {
	otFields := map[string]bool{}
	for _, f := range ot.Fields {
		otFields[f.Name] = true
	}
	for _, idx := range indexes {
		hasAllFields := true
		for _, f := range idx.Fields {
			_, ok := otFields[f.Name]
			hasAllFields = hasAllFields && ok
		}
		if hasAllFields {
			return idx, nil
		}
	}
	return Index{}, fmt.Errorf("No suitable index for triggers")
}

func selectKeyCandidates(t Table) ([]Index, error) {
	var indexes []Index
	for _, idx := range t.Indexes {
		// todo: add nullability check
		if idx.Unique {
			indexes = append(indexes, idx)
		}
	}
	// todo: handle empty indexes
	return indexes, nil
}

func triggerExists(db *sql.DB, schema, trigger string) (bool, error) {
	var exists int
	err := db.QueryRow("SELECT COUNT(*) as c FROM INFORMATION_SCHEMA.TRIGGERS WHERE TRIGGER_SCHEMA = ? AND TRIGGER_NAME = ?", schema, trigger).Scan(&exists)
	if err != nil {
		return false, err
	}
	return exists > 0, nil
}
func tableName(prefix string, t Table) string {
	// todo: loop to find table name
	return fmt.Sprintf("%s%s", prefix, t.Name)
}

func duplicateTable(db *sql.DB, t Table) (string, error) {
	name := tableName("pt_osc_", t)
	// todo: re-reate table from t attributes; it has to rename
	_, err := db.Exec(fmt.Sprintf("CREATE TABLE %s like %s", quote(name), quote(t.Name)))
	if err != nil {
		return "", err
	}
	return name, nil
}

func applyDDL(db *sql.DB, tableName, ddl string) error {
	_, err := db.Exec(fmt.Sprintf("ALTER TABLE %s %s", quote(tableName), ddl))
	return err
}

type Table struct {
	Name    string
	Fields  []Field
	Indexes []Index
}

func (t Table) String() string {
	name := t.Name
	var parts []string
	for _, f := range t.Fields {
		parts = append(parts, fmt.Sprintf("%v: %v", f.Name, f.Definition))
	}
	for _, f := range t.Indexes {
		parts = append(parts, fmt.Sprintf("%v primary(%v) unique(%v)", f.Name, f.Primary, f.Unique))
	}
	return fmt.Sprintf("%s {%s}", name, strings.Join(parts, ","))
}

type Field struct {
	Name       string
	Definition string
}

type Index struct {
	Name    string
	Primary bool
	Unique  bool
	Fields  []Field
}

type ChangeCapture struct {
	db     *sql.DB
	o      Table
	n      Table
	schema string
}

type ChangeCaptureHealthChecker struct{}

func (hc *ChangeCaptureHealthChecker) Check() healthy {
	return healthy{"changecapture", "ok", "change capture is fine"}
}
func (cc *ChangeCapture) HealhyChecker() ChangeCaptureHealthChecker {
	// return a health checker that can be used to see if shadow table is receiving data
	// not a problem to triggers :)
	return ChangeCaptureHealthChecker{}
}

func (cc *ChangeCapture) Run(ctx context.Context) {
	keysN, err := selectKeyCandidates(cc.o)
	if err != nil {
		log.Fatal("No candidate index for trigger")
	}
	uniqueKey, err := selectKey(keysN, cc.o)
	if err != nil {
		log.Fatal("No index for trigger")
	}

	triggers := make(map[string]string, 3)
	for k, v := range map[string]string{"ins": instrigger, "upd": deltrigger, "del": updtrigger} {
		exists, err := triggerExists(cc.db, cc.schema, k)

		if err != nil {
			log.Fatal(err)
		}

		if !exists {
			t, err := buildTrigger(cc.schema, k, cc.o, cc.n, v, uniqueKey)
			if err != nil {
				log.Fatal(err)
			}
			triggers[k] = t
		}
	}

	for k, t := range triggers {
		log.Printf("Creating trigger %s %s", k, "")
		_, err := cc.db.Exec(t)
		if err != nil {
			log.Fatal(err)
		}
	}
	//fmt.Printf("-%s-\n", triggers)
	<-ctx.Done()
}

type TableInspector struct {
	db *sql.DB
}

func (ti *TableInspector) parse(ddl string) (Table, error) {
	// todo: dummy parser, use either - hard learned regex from percona or use proper parser
	tableNameReg := regexp.MustCompile(`(?i)CREATE (?:TEMPORARY )?TABLE\s+(` + "`.+?`)")
	matches := tableNameReg.FindStringSubmatch(ddl)
	var tName string
	if len(matches) == 2 {
		tName = unquote(matches[1])
	} else {
		return Table{}, fmt.Errorf("Unable to find table name at %s", ddl)
	}
	tbody := strings.Replace(ddl, matches[0], "", 1)
	tableLines := strings.Split(tbody, "\n")
	colReg := regexp.MustCompile("^  `([^`]*)` (.*),$") // todo: currently assumes tables ends in primary key
	fields := []Field{}
	for _, l := range tableLines {
		matches := colReg.FindStringSubmatch(l)
		if len(matches) == 3 {
			colName := unquote(matches[1])
			colDef := matches[2]
			fields = append(fields, Field{Name: colName, Definition: colDef})
		}
	}

	idxReg := regexp.MustCompile(`  (?P<type>.*)*KEY\s*(?P<name>\x60[^\x60]+\x60)*\s*\((?P<fields>.*)\),?`)
	//(\x60[^\x60]+\x60)+(,\x60[^\x60]+\x60)
	indexes := []Index{}
	for _, l := range tableLines {
		matches := idxReg.FindStringSubmatch(l)
		if matches == nil {
			continue
		}
		idxs := map[string]string{}
		for i, n := range idxReg.SubexpNames() {
			idxs[n] = matches[i]
		}
		isPrimary := strings.TrimSpace(strings.ToLower(idxs["type"])) == "primary"
		isUnique := strings.TrimSpace(strings.ToLower(idxs["type"])) == "unique" || isPrimary
		var name string
		if n, ok := idxs["name"]; ok {
			name = unquote(n)
		}
		if isPrimary {
			name = "primary"
		}
		fields := []Field{}
		fieldsNames, ok := idxs["fields"]
		fieldReg := regexp.MustCompile("\x60([^\x60]+)\x60")
		if ok {
			fieldMatches := fieldReg.FindAllStringSubmatch(fieldsNames, -1)
			for _, fName := range fieldMatches {
				fields = append(fields, Field{Name: fName[1]})
			}
		}
		indexes = append(indexes, Index{Name: name, Primary: isPrimary, Unique: isUnique, Fields: fields})
	}

	return Table{Name: tName, Fields: fields, Indexes: indexes}, nil
}

func (ti *TableInspector) getTable(name string) (string, error) {
	// get first table definition
	var table string
	var ddl string
	if err := ti.db.QueryRow("show create table "+quote(name)).Scan(&table, &ddl); err != nil {
		return "", err
	}
	return ddl, nil
}

func (ti *TableInspector) GetTable(name string) (Table, error) {
	ddl, err := ti.getTable(name)
	if err != nil {
		return Table{}, err
	}
	return ti.parse(ddl)
}

type TableSwapper struct {
	db *sql.DB
}

func (ts TableSwapper) Swap(o, n Table) {
	oldTable := tableName("pt_old_", o)
	fmt.Printf("ALTER TABLE RENAME %s TO %s, RENAME %s TO %s", quote(o.Name), quote(oldTable), quote(n.Name), quote(o.Name))
}

type HealthReporter struct {
	mu         sync.RWMutex
	unhealthy  map[string]string
	lastUpdate time.Time
}

func (h *HealthReporter) Run(ctx context.Context, hcs []HealthChecker, cch ChangeCaptureHealthChecker) {
	hosts := map[string]bool{}
	for {
		select {
		case <-ctx.Done():
			return
		default:
			ccc := cch.Check()
			h.Tick(ccc.name)
			switch ccc.status {
			case "ok":
				// fine
			case "not ok":
				fmt.Printf("data not copied to target table")
				continue
			}
			for _, hc := range hcs {
				h.Tick(hc.host)
				health := hc.Check()
				switch health.status {
				case "ok":
					if hosts[health.name] {
						fmt.Printf("lag on host %s is resolved\n", health.name)
					}
					h.Remove(health.name)
					hosts[health.name] = false
				case "not ok":
					if !hosts[hc.host] {
						fmt.Printf("host %v not ok: %s\n", health.name, health.message)
					}
					h.Add(health.name, health.message)
					hosts[health.name] = true
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (h *HealthReporter) Healthy() (string, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()

	// unhealthy due to ?
	if len(h.unhealthy) > 0 {
		var msgs []string
		for k, m := range h.unhealthy {
			msgs = append(msgs, fmt.Sprintf("%s: %s", k, m))
		}
		return strings.Join(msgs, "; "), false
	}

	// elapsed time since last verification to hosts
	elapsed := time.Since(h.lastUpdate)
	if elapsed > 500*time.Millisecond {
		// todo: calculate metric per host, not global
		return fmt.Sprintf("elapsed %d ms since last report, unsafe to consider healthy", elapsed.Milliseconds()), false
	}
	return "", true
}

func (h *HealthReporter) Tick(server string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lastUpdate = time.Now()
	// todo: use k properly, remove lint issues from draft
	strings.ToLower(server)
}

func (h *HealthReporter) Add(k, msg string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.unhealthy[k] = msg
}

func (h *HealthReporter) Remove(k string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.unhealthy[k]
	if ok {
		delete(h.unhealthy, k)
	}
}

type EWA struct {
	l   sync.Mutex
	avg int64
	a   float64
}

func (ewa *EWA) Add(avg float64) {
	ewa.l.Lock()
	defer ewa.l.Unlock()
	ewa.avg = max(int64((float64(ewa.avg)*ewa.a)+(1.0-ewa.a)*avg), 1)
}

func (ewa *EWA) Value() int64 {
	ewa.l.Lock()
	defer ewa.l.Unlock()
	return ewa.avg
}

type Nibbler struct {
	o       Table
	bs      Boundaries
	lastIds []any
	ewa     *EWA
	done    bool
	i       Index
}

type Boundary struct {
	lower  any
	higher any
}

type CopyBatch struct {
	batch int64
	bs    Boundaries
	ok    bool
}

type Boundaries struct {
	Lower  []any
	Higher []any
}

func TableBoundaries(db *sql.DB, t Table, s Index) Boundaries {
	findValue := func(f, name string, indexes []string, values []any) any {
		var where strings.Builder
		where.WriteString("1=1")
		for _, i := range indexes {
			fmt.Fprintf(&where, " AND %s = ?", quote(i))
		}
		sqlStmt := fmt.Sprintf("select %s(%s) from %s WHERE %s", f, quote(name), t.Name, where.String())
		var row *sql.Row
		if len(values) > 0 {
			row = db.QueryRow(sqlStmt, values...)
		} else {
			row = db.QueryRow(sqlStmt)
		}
		var value any
		if err := row.Scan(&value); err != nil {
			log.Fatal(err)
		}
		return value
	}

	fields := []string{}
	minValues := []any{}
	maxValues := []any{}
	for _, i := range s.Fields {
		minValue := findValue("min", i.Name, fields, minValues)
		maxValue := findValue("max", i.Name, fields, maxValues)
		minValues = append(minValues, minValue)
		maxValues = append(maxValues, maxValue)
		fields = append(fields, i.Name)
	}
	return Boundaries{Lower: minValues, Higher: maxValues}
}

func condition(op string, n []Field, values []any) (string, []any) {
	conds := []string{}
	fields := []string{}
	params := []any{}
	for i, f := range n {
		name := quote(f.Name)
		conditions := []string{}
		for _, pf := range fields {
			conditions = append(conditions, fmt.Sprintf("%s = ?", pf))
		}
		fields = append(fields, name)
		if i == len(n)-1 {
			conditions = append(conditions, fmt.Sprintf("%s %s= ?", name, op))
		} else {
			conditions = append(conditions, fmt.Sprintf("%s %s ?", name, op))
		}
		conds = append(conds, strings.Join(conditions, " AND "))
		for i := 0; i < len(conditions); i++ {
			params = append(params, values[i])
		}
	}

	query := fmt.Sprintf("( %s )", strings.Join(conds, " ) OR ( "))
	return query, params
}

func (n *Nibbler) Nibble(db *sql.DB) *Boundaries {
	// max / min known id min known ids
	// explain select id from user order by id desc limit 1;
	// explain select id from user order by id asc limit 1;
	// start nibbling
	// explain select id from user where id >= minid order by id desc limit 10000;
	if n.done {
		return nil
	}
	var fieldsNames []string
	for _, i := range n.i.Fields {
		fieldsNames = append(fieldsNames, quote(i.Name))
	}

	fields := strings.Join(fieldsNames, ",")

	whereLowerStmt, lowerParams := condition(">", n.i.Fields, n.lastIds)
	whereUpperStmt, upperParams := condition("<", n.i.Fields, n.bs.Higher)

	sqlStmt := fmt.Sprintf("select %s from %s where (%s) AND (%s) order by %s asc limit 1 offset ?", fields, quote(n.o.Name), whereLowerStmt, whereUpperStmt, fields)

	var params []any
	for _, p := range lowerParams {
		params = append(params, p)
	}
	for _, p := range upperParams {
		params = append(params, p)
	}

	params = append(params, n.ewa.Value())

	row := db.QueryRow(sqlStmt, params...)

	nextIds := make([]any, len(fieldsNames))
	nextIdsArgs := make([]any, len(fieldsNames))
	for i := range fieldsNames {
		nextIdsArgs[i] = &nextIds[i]
	}

	if err := row.Scan(nextIdsArgs...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// ops might be final batch, confirm first
			n.done = true
			return &Boundaries{n.lastIds, n.bs.Higher}
		}
		log.Fatal(err)
		return nil
	}

	bs := Boundaries{n.lastIds, nextIds}

	// no loop around nextid = LastId
	if reflect.DeepEqual(nextIds, n.bs.Higher) {
		n.done = true
	}

	whereLowerStmt, lowerParams = condition(">", n.i.Fields, nextIds)
	whereUpperStmt, upperParams = condition("<", n.i.Fields, n.bs.Higher)

	var nparams []any
	for _, p := range lowerParams {
		nparams = append(nparams, p)
	}
	for _, p := range upperParams {
		nparams = append(nparams, p)
	}

	// compute next id
	nSqlStmt := fmt.Sprintf("select %s from %s where (%s) AND (%s) order by %s asc limit 1", fields, quote(n.o.Name), whereLowerStmt, whereUpperStmt, fields)
	nrow := db.QueryRow(nSqlStmt, nparams...)
	nIds := make([]any, len(fieldsNames))
	nIdsArgs := make([]any, len(fieldsNames))
	for i := range fieldsNames {
		nIdsArgs[i] = &nIds[i]
	}
	if err := nrow.Scan(nIdsArgs...); err != nil {
		log.Fatal(err)
		return nil
	}

	n.lastIds = nIds
	return &bs
}

func (dc DataCopy) dataCopy(db *sql.DB, bs Boundaries) (int64, int64, error) {
	fs := map[string]bool{}
	for _, f := range dc.o.Fields {
		fs[f.Name] = false
	}

	for _, f := range dc.n.Fields {
		if _, ok := fs[f.Name]; ok {
			fs[f.Name] = true
		}
	}
	var fields []string
	for k, v := range fs {
		if v {
			fields = append(fields, quote(k))
		}
	}

	var fieldsNames []string
	for _, i := range dc.i.Fields {
		fieldsNames = append(fieldsNames, quote(i.Name))
	}

	whereLowerStmt, lowerParams := condition(">", dc.i.Fields, bs.Lower)
	whereUpperStmt, upperParams := condition("<", dc.i.Fields, bs.Higher)

	var params []any
	for _, p := range lowerParams {
		params = append(params, p)
	}
	for _, p := range upperParams {
		params = append(params, p)
	}
	sql := "INSERT IGNORE INTO " + quote(dc.n.Name) + " (" + strings.Join(fields, ", ") + ")" + " SELECT " + strings.Join(fields, ", ") + " FROM " + quote(dc.o.Name) +
		" FORCE INDEX (" + quote(dc.i.Name) + ") WHERE (" + whereLowerStmt + ") AND (" + whereUpperStmt + ") order by " + strings.Join(fieldsNames, ",")
	now := time.Now()
	r, err := db.Exec(sql, params...)
	if err != nil {
		log.Fatal(err)
	}

	elapsed := time.Since(now)

	n, err := r.RowsAffected()
	if err != nil {
		log.Fatal(err)
	}

	return n, elapsed.Milliseconds(), nil
}

type DataCopy struct {
	db  *sql.DB
	ewa *EWA
	o   Table
	n   Table
	i   Index
}

func (dc DataCopy) CopyBatch(bs Boundaries) {
	//defer func() { fmt.Printf("worker done %v\n", i) }()
	//defer wg.Done()
	//fmt.Printf("worker started %v\n", i)
	//for bs := range cb {
	rows, time, err := dc.dataCopy(dc.db, bs)
	if err != nil {
		log.Fatal(err)
	}
	if rows > 0 {
		nibbleTime := (float64(rows) / float64(time)) // target - r/ms
		// todo make debug
		fmt.Printf("pt_osc,table_name=`s`.`%s` %vr %vms %vr/ms avg(%v)\n", dc.o.Name, rows, time, nibbleTime, dc.ewa.Value())
		dc.ewa.Add(100.0 * nibbleTime)
	}
	//}
}

// lazy way to know inprogress batches and mark lowest value O(n) with very small N
type Watermark struct {
	mu     sync.Mutex
	values map[int64]bool // golang set
}

func (w *Watermark) Add(i int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.values[i] = true
}

func (w *Watermark) Done(i int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.values, i)
}

func (w *Watermark) Min() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	var m int64 // todo: not assume uint64
	m = (1 << 63) - 1
	for k := range w.values {
		if k < m {
			m = k
		}
	}
	return m
}

type HistoryTracker struct {
	db *sql.DB
}

func (ht *HistoryTracker) Setup(bs Boundaries, o, n Table, idx Index) int64 {
	_, err := ht.db.Exec(`CREATE TABLE IF NOT EXISTS s.pt_osc_history (
      id INT UNSIGNED AUTO_INCREMENT PRIMARY KEY,
      job INT UNSIGNED,
      batch INT UNSIGNED,
      lower JSON DEFAULT NULL,
      higher JSON DEFAULT NULL,
      done BOOLEAN DEFAULT FALSE,
      source VARCHAR(64) DEFAULT NULL,
      target VARCHAR(64) DEFAULT NULL,
      selected_idx VARCHAR(64) DEFAULT NULL
  )`)
	if err != nil {
		log.Fatal(err)
	}

	l, err := encodeBoundary(bs.Lower)
	if err != nil {
		log.Fatal(err)
	}
	u, err := encodeBoundary(bs.Higher)
	if err != nil {
		log.Fatal(err)
	}
	r, err := ht.db.Exec("INSERT INTO s.pt_osc_history (lower, higher, source, target, selected_idx) VALUES (?, ?, ?, ?, ?)", l, u, o.Name, n.Name, idx.Name) // parent job id
	id, err := r.LastInsertId()
	if err != nil {
		log.Fatal(err)
	}
	return id
}

func (ht *HistoryTracker) LastBatch(jobId int64) CopyBatch {
	row := ht.db.QueryRow("SELECT batch, lower, higher from s.pt_osc_history WHERE job = ? order by batch desc limit 1", jobId)
	var batch int64
	var lower []byte
	var higher []byte

	if err := row.Scan(&batch, &lower, &higher); err != nil {
		log.Fatal(err)
	}

	lowerBoundary := decodeBoundary(lower)
	higherBoundary := decodeBoundary(higher)
	return CopyBatch{batch: batch, bs: Boundaries{lowerBoundary, higherBoundary}}
}
func (ht *HistoryTracker) Load(jobId int64) (string, string, string, Boundaries) {
	row := ht.db.QueryRow("SELECT source, target, lower, higher, selected_idx from s.pt_osc_history WHERE id = ?", jobId)
	var source string
	var target string
	var lower []byte
	var higher []byte
	var selected_idx string
	if err := row.Scan(&source, &target, &lower, &higher, &selected_idx); err != nil {
		log.Fatal(err)
	}
	lowerBoundary := decodeBoundary(lower)
	higherBoundary := decodeBoundary(higher)

	return source, target, selected_idx, Boundaries{lowerBoundary, higherBoundary}
}

func (ht *HistoryTracker) PendingBatches(jobId int64) []CopyBatch {
	rows, err := ht.db.Query("SELECT batch, lower, higher from s.pt_osc_history WHERE job = ? AND done = false", jobId)
	if err != nil {
		log.Fatal(err)
	}
	var copyBatch []CopyBatch
	for rows.Next() {
		var batch int64
		var lower []byte
		var higher []byte
		if err := rows.Scan(&batch, &lower, &higher); err != nil {
			log.Fatal(err)
		}
		lowerBoundary := decodeBoundary(lower)
		higherBoundary := decodeBoundary(higher)
		copyBatch = append(copyBatch, CopyBatch{batch: batch, bs: Boundaries{lowerBoundary, higherBoundary}})
	}
	return copyBatch
}

func (ht *HistoryTracker) Save(jobId, batch int64, bs Boundaries) {

	l, err := encodeBoundary(bs.Lower)
	if err != nil {
		log.Fatal(err)
	}
	u, err := encodeBoundary(bs.Higher)
	if err != nil {
		log.Fatal(err)
	}
	_, err = ht.db.Exec("INSERT INTO s.pt_osc_history (job, batch, lower, higher) values (?, ?, ?, ?) ", jobId, batch, l, u)
	if err != nil {
		log.Fatal(err)
	}
}

func (ht *HistoryTracker) Done(jobId, batch int64) {
	//fmt.Printf("Job %d done\n", jobId)
	e, err := ht.db.Exec("UPDATE s.pt_osc_history SET done = true WHERE job = ? AND batch = ?", jobId, batch)
	if err != nil {
		log.Fatal(err)
	}
	r, err := e.RowsAffected()
	if err != nil {
		log.Fatal(err)
	}
	if r != 1 {
		log.Fatalf("Updated more than 1 history entry")
	}
}

type VBoundary struct {
	Type  string          `json:"type"`
	Value json.RawMessage `json:"value"`
}

func encodeBoundary(s []any) ([]byte, error) {
	bs := []VBoundary{}
	for _, b := range s {
		d, err := json.Marshal(b)
		if err != nil {
			log.Fatal(err)
		}
		bs = append(bs, VBoundary{Type: fmt.Sprintf("%T", b), Value: d})
	}
	return json.Marshal(bs)
}

func decodeBoundary(s []byte) []any {
	var bs []VBoundary
	err := json.Unmarshal(s, &bs)
	if err != nil {
		log.Fatal(err)
	}
	var out []any
	for _, d := range bs {
		switch d.Type {
		case "[]uint8":
			var data []byte
			err := json.Unmarshal(d.Value, &data)
			if err != nil {
				log.Fatal(err)
			}
			out = append(out, data)
		case "int", "int64":
			var data int64
			err := json.Unmarshal(d.Value, &data)
			if err != nil {
				log.Fatal(err)
			}
			out = append(out, data)
		case "time.Time":
			var data time.Time
			err := json.Unmarshal(d.Value, &data)
			if err != nil {
				log.Fatal(err)
			}
			out = append(out, data)
		default:
			var data any // go auto-parse types correctly
			err := json.Unmarshal(d.Value, &data)
			if err != nil {
				log.Fatal(err)
			}
			out = append(out, data)
		}
	}
	return out
}

func main() {
	fmt.Fprintf(os.Stderr, "Type 'I ACK' to continue, or anything else to abort: ")
	answer, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		panic(fmt.Sprintf("reading confirmation: %w", err))
	}
	if strings.TrimSpace(answer) != "I ACK" {
		panic(fmt.Errorf("aborted: experimental acknowledgement not given"))
	}
	log.SetFlags(log.LstdFlags | log.Lshortfile)
	args := os.Args[1:]
	var jobId int64
	var workers int64
	workers, _ = strconv.ParseInt(args[0], 10, 64)
	resume := false
	if len(args) == 2 {
		job, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil {
			log.Fatalf("Unable to parse job %s", args[1])
		}
		resume = true
		jobId = job
	}

	db, err := sql.Open("mysql", fmt.Sprintf("%s@tcp(localhost:3306)/s", upass))
	if err != nil {
		panic(err)
	}
	defer db.Close()
	// See "Important settings" section.
	db.SetConnMaxLifetime(time.Minute * 3)
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(10)

	if err := db.Ping(); err != nil {
		panic(err.Error()) // proper error handling instead of panic in your app
	}

	fmt.Println("conn bootstrap done")
	if !resume {
		fmt.Println("cleaning up triggers and tmp tables for testing")
		// todo: recovery flow
		db.Exec("DROP TABLE IF EXISTS s.pt_osc_history")
		db.Exec("DROP TRIGGER IF EXISTS s.ins")
		db.Exec("DROP TRIGGER IF EXISTS s.upd")
		db.Exec("DROP TRIGGER IF EXISTS s.del")
		db.Exec("DROP TABLE IF EXISTS s.pt_osc_user")
		if _, err := db.Exec("CREATE SCHEMA IF NOT EXISTS ptosc"); err != nil {
			log.Fatal(err)
		}

		if _, err := db.Exec("DROP TABLE IF EXISTS ptosc.monitoring"); err != nil {
			log.Fatal(err)
		}

		if _, err := db.Exec("CREATE TABLE IF NOT EXISTS ptosc.monitoring(id int unsigned auto_increment primary key, epoch bigint not null)"); err != nil {
			log.Fatal(err)
		}

		milliseconds := time.Now().UnixMilli()
		_, err = db.Exec("INSERT INTO ptosc.monitoring (epoch) VALUE (?)", milliseconds)
		if err != nil {
			log.Fatal(err)
		}
	}

	fmt.Println("monitoring setup done, setting up replication")
	//replicasDSN := replicaList(db)
	replicasDSN := replicaListFromTable(db)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go lagHeartbeat(ctx, db, 500)
	healthyCheckers := []HealthChecker{}
	// todo:  make auto-refresh for replica delay watchers
	for _, replicaDSN := range replicasDSN {
		db, err := sql.Open("mysql", replicaDSN)
		if err != nil {
			log.Fatal(err)
		}
		defer db.Close() // close conn only at the end, risky stacking defers
		var serverId int64
		if err := db.QueryRow("SELECT @@server_id").Scan(&serverId); err != nil {
			log.Fatal(err)
		}
		name := fmt.Sprintf("server-%d", serverId)
		hc := HealthChecker{
			db,
			name,
			1000,
			0,
		} // lag
		healthyCheckers = append(healthyCheckers, hc)
	}

	ht := HistoryTracker{db}
	sTableName := "user"
	var tTableName string
	var uniqueKeyName string
	var boundaries Boundaries
	if resume {
		sTableName, tTableName, uniqueKeyName, boundaries = ht.Load(jobId) // todo: code needs a better 'Job' representation struct
	}

	ti := TableInspector{db}
	o, err := ti.GetTable(sTableName)
	if err != nil {
		log.Fatal(err)
	}

	if !resume {
		tTableName, err = duplicateTable(db, o)
		if err != nil {
			log.Fatal(err)
		}
		if err := applyDDL(db, tTableName, `ADD COLUMN new_col INT NULL`); err != nil {
			log.Fatal(err)
		}
	}

	n, err := ti.GetTable(tTableName)
	if err != nil {
		log.Fatal(err)
	}

	fmt.Println("Setting up cdc")
	cc := ChangeCapture{
		db,
		o,
		n,
		"s",
	}
	go cc.Run(ctx)

	// watch healthy
	hr := HealthReporter{
		mu:        sync.RWMutex{},
		unhealthy: map[string]string{},
	}
	fmt.Println("Setting up healthchecker")
	go hr.Run(ctx, healthyCheckers, cc.HealhyChecker())

	//ewa := &EWA{avg: 1000, a: 0.95}
	var uniqueKey Index

	if !resume {
		keysN, err := selectKeyCandidates(n)
		if err != nil {
			log.Fatal("No candidate index for trigger")
		}
		uniqueKey, err = selectKey(keysN, o)
		if err != nil {
			log.Fatal("No index for trigger")
		}
	} else {
		for _, i := range o.Indexes {
			if i.Name == uniqueKeyName {
				uniqueKey = i
				break
			}
		}
	}
	if !resume {
		boundaries = TableBoundaries(db, o, uniqueKey)
	}

	rcb := CopyBatch{}
	startBound := boundaries.Lower
	if resume {
		// todo: check if all jobs are done and last batch higher == job higher to avoid re-running final batch more than once
		rcb = ht.LastBatch(jobId)
		startBound = rcb.bs.Higher
	}

	bs, _ := json.Marshal(boundaries)
	log.Printf("Lower - Upper: %s", string(bs))

	tableSlicer := Nibbler{
		o,
		boundaries,
		startBound,
		&EWA{avg: 100000, a: 0.80}, // not adjusted ewa, when an interface, use a ConstantInterface implementation
		false,
		uniqueKey,
	}

	if !resume {
		jobId = ht.Setup(boundaries, o, n, uniqueKey)
	}

	// data copy
	//workers = 8

	wsg := sync.WaitGroup{}
	now := time.Now()

	resultChan := make(chan CopyBatch)
	works := make(chan CopyBatch)
	nibbleCtx, nibbleCancel := context.WithCancel(ctx)

	go func() {
		defer close(works)
		// first feed in failed batches
		for _, cb := range ht.PendingBatches(jobId) {
			select {
			case works <- cb:
				// pass
			case <-nibbleCtx.Done():
				return
			}
		}
		for i := rcb.batch + 1; ; i++ {
			bs := tableSlicer.Nibble(db)
			if bs == nil {
				break
			}
			ht.Save(jobId, i, *bs) // ensures batch is registered so that work can be tracked
			select {
			case <-nibbleCtx.Done():
				return
			case works <- CopyBatch{batch: i, bs: *bs}:
				// pass
			}
		}
	}()

	for w := range workers {
		wsg.Add(1)
		go func() {
			defer wsg.Done()
			ewa := &EWA{avg: 1000, a: 0.90}
			for cb := range works {
				ok := false
				for retries := 0; retries < 3 && !ok; retries++ { // todo: clone db conn; within routine, avoid channeling madless
					//fmt.Printf("working %d starting batch %d\n", w, cb.batch)
					//defer fmt.Printf("worker %d done\n", i)
					nibbler := Nibbler{o, cb.bs, cb.bs.Lower, ewa, false, uniqueKey}
					//fmt.Printf("nibble ewa : %d\n", ewa.Value())
					dc := DataCopy{db, ewa, o, n, uniqueKey}
					health := 1
					for {
						if msg, ok := hr.Healthy(); !ok {
							if health == 1 {
								fmt.Printf("healthy %d %s\n", w, msg)
							}
							time.Sleep(100 * time.Millisecond)
							health = 0
							continue
						}
						health = 1
						sbs := nibbler.Nibble(db)
						if sbs == nil {
							break
						}
						dc.CopyBatch(*sbs)
					}
					//if rand.Int63n(10) < 0 {
					//force random failure - for testing
					//} else {
					ok = true
					//}
				}
				//fmt.Printf("result %d: %v\n", cb.batch, ok)
				resultChan <- CopyBatch{batch: cb.batch, bs: cb.bs, ok: ok}
			}
		}()
	}
	go func() {
		// wait for workers than release main loop
		wsg.Wait()
		close(resultChan)
	}()

	failed := false
	for f := range resultChan {
		if f.ok {
			ht.Done(jobId, f.batch)
		} else {
			if !failed { // first failure
				nibbleCancel()
			}
			failed = true
		}
	}

	elapsed := time.Since(now)
	fmt.Printf("Time to copy %v: \n", elapsed.Seconds())
	if failed {
		fmt.Printf("some failed copied, retry job %d \n", jobId)
		return
	}
	ts := TableSwapper{db}
	ts.Swap(o, n)
	db.Exec("DROP TRIGGER IF EXISTS s.ins")
	db.Exec("DROP TRIGGER IF EXISTS s.upd")
	db.Exec("DROP TRIGGER IF EXISTS s.del")
	//time.Sleep(time.Duration(1) * time.Second)
}
