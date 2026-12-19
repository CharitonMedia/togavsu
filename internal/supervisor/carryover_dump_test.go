package supervisor

import (
	"reflect"
	"strings"
	"testing"
)

const carryTestDump = `--
-- PostgreSQL database dump
--

SET statement_timeout = 0;
SET standard_conforming_strings = on;

CREATE FUNCTION core.touch() RETURNS trigger
    LANGUAGE plpgsql
    AS $_$
BEGIN
  -- a body that looks like data; must not be read
COPY core.fake (a) FROM stdin;
  RETURN NEW;
END;
$_$;

COMMENT ON TABLE core.practice_records IS 'one row; per (kind, id)
COPY core.fake2 (a) FROM stdin;';

CREATE TABLE core.practice_records (
    kind text NOT NULL,
    id text NOT NULL,
    seq bigint NOT NULL,
    body text NOT NULL
);

CREATE TABLE "Mod Schema"."Odd ""Name""" (
    "Col A" text
);

--
-- Data for Name: practice_records; Type: TABLE DATA; Schema: core; Owner: -
--

COPY core.practice_records (kind, id, seq, body) FROM stdin;
matter	m1	1	{"id":"m1","name":"Smith"}
time	t1	2	{"id":"t1","matter_id":"m1","note":"tab\\there"}
note	n1	3	{"id":"n1"}
\.


COPY "Mod Schema"."Odd ""Name""" ("Col A") FROM stdin;
x
x
\N
\.


COPY core.sessions (id) FROM stdin;
s1
\.

COPY core.portable_installation_identity (singleton, installation_id) FROM stdin;
t	installation-a
\.


ALTER TABLE ONLY core.practice_records
    ADD CONSTRAINT practice_records_pkey PRIMARY KEY (kind, id);

ALTER TABLE ONLY core.sessions
    ADD CONSTRAINT sessions_pkey PRIMARY KEY (id);
`

func TestParseDumpReadsCopyAndKeys(t *testing.T) {
	data, err := ParseDump(strings.NewReader(carryTestDump), func(name string) bool { return !CarrySkipped(name) })
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := data["core.fake"]; ok {
		t.Fatal("read COPY inside a dollar-quoted body")
	}
	if _, ok := data["core.fake2"]; ok {
		t.Fatal("read COPY inside a string literal")
	}
	if _, ok := data["core.sessions"]; ok {
		t.Fatal("kept a skipped table")
	}
	if _, ok := data["core.portable_installation_identity"]; ok {
		t.Fatal("carried work could replace the restored installation identity")
	}
	pr := data["core.practice_records"]
	if pr == nil {
		t.Fatalf("tables = %v", data)
	}
	if !reflect.DeepEqual(pr.Key, []string{"kind", "id"}) {
		t.Fatalf("key = %v", pr.Key)
	}
	if !reflect.DeepEqual(pr.Columns, []string{"kind", "id", "seq", "body"}) || len(pr.Rows) != 3 {
		t.Fatalf("practice_records = %+v", pr)
	}
	if got := pr.Rows[1][3]; got != `{"id":"t1","matter_id":"m1","note":"tab\\there"}` {
		t.Fatalf("raw field changed: %q", got)
	}
	odd := data[`Mod Schema.Odd "Name"`]
	if odd == nil || !reflect.DeepEqual(odd.Columns, []string{"Col A"}) || len(odd.Rows) != 3 || odd.Rows[2][0] != CarryNull || len(odd.Key) != 0 {
		t.Fatalf("quoted table = %+v", odd)
	}
}

func TestParseDumpErrors(t *testing.T) {
	cases := map[string]string{
		"no end marker": "COPY core.a (x) FROM stdin;\n1\n",
		"field count":   "COPY core.a (x, y) FROM stdin;\n1\n\\.\n",
		"open string":   "SELECT 'abc\n",
		"no schema":     "COPY a (x) FROM stdin;\n\\.\n",
	}
	for name, dump := range cases {
		if _, err := ParseDump(strings.NewReader(dump), nil); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestParseDumpLastLineWithoutNewline(t *testing.T) {
	data, err := ParseDump(strings.NewReader("COPY core.a (x) FROM stdin;\n1\n\\."), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(data["core.a"].Rows) != 1 {
		t.Fatalf("rows = %v", data["core.a"].Rows)
	}
}

func carryTable(name string, key, cols []string, rows ...string) *CarryTable {
	t := &CarryTable{Name: name, Key: key, Columns: cols}
	for _, r := range rows {
		t.Rows = append(t.Rows, strings.Split(r, "\t"))
	}
	return t
}

func TestCarryDiffKeyed(t *testing.T) {
	cols := []string{"kind", "id", "seq", "body"}
	key := []string{"kind", "id"}
	saved := CarryData{
		"core.practice_records": carryTable("core.practice_records", key, append(cols, "added_later"),
			"matter\tm1\t1\t{\"name\":\"Smith\"}\tx",
			"time\tt1\t2\t{\"matter_id\":\"m1\",\"hours\":2}\ty",
			"time\tt2\t3\t{\"matter_id\":\"m1\"}\t\\N",
		),
		"core.only_saved": carryTable("core.only_saved", []string{"id"}, []string{"id", "matter_id"}, "7\tm9"),
	}
	restored := CarryData{
		"core.practice_records": carryTable("core.practice_records", key, cols,
			"matter\tm1\t1\t{\"name\":\"Smith\"}",
			"time\tt1\t2\t{\"matter_id\":\"m1\",\"hours\":1}",
			"note\tn0\t0\t{\"matter_id\":\"m2\"}",
		),
		"core.only_restored": carryTable("core.only_restored", []string{"id"}, []string{"id"}, "1"),
	}
	items := CarryDiff(saved, restored)
	byID := map[string]CarryItem{}
	for _, it := range items {
		byID[it.Table+"/"+it.RecordID] = it
	}
	if len(items) != 4 {
		t.Fatalf("items = %+v", items)
	}
	if it := byID["core.practice_records/t1"]; it.Op != CarryChanged || !reflect.DeepEqual(it.Fields, []string{"body"}) || it.Kind != "time" || it.MatterID != "m1" || it.Restored == nil {
		t.Fatalf("changed = %+v", it)
	}
	if it := byID["core.practice_records/t2"]; it.Op != CarryAdded || it.MatterID != "m1" || len(it.Saved) != 5 || it.Restored != nil {
		t.Fatalf("added = %+v", it)
	}
	if it := byID["core.practice_records/n0"]; it.Op != CarryDeleted || it.MatterID != "m2" || it.Saved != nil || it.Key != CarryKey("core.practice_records", []string{"note", "n0"}) {
		t.Fatalf("deleted = %+v", it)
	}
	if it := byID["core.only_saved/7"]; it.Op != CarryAdded || it.MatterID != "m9" {
		t.Fatalf("new table = %+v", it)
	}
	if _, ok := byID["core.only_restored/1"]; ok {
		t.Fatal("a table missing from the safety backup listed its rows as deleted")
	}
	if !reflect.DeepEqual(CarryDiff(saved, restored), items) {
		t.Fatal("order is not stable")
	}
}

func TestCarryDiffMatterRecordAndHistory(t *testing.T) {
	saved := CarryData{
		"core.practice_records": carryTable("core.practice_records", []string{"kind", "id"}, []string{"kind", "id", "body"}, "matter\tm5\t{}"),
		"core.audit_log":        carryTable("core.audit_log", []string{"id"}, []string{"id", "entity_id"}, "9\tm5"),
	}
	items := CarryDiff(saved, CarryData{})
	if len(items) != 2 {
		t.Fatalf("items = %+v", items)
	}
	for _, it := range items {
		switch it.Table {
		case "core.practice_records":
			if it.MatterID != "m5" || it.History {
				t.Fatalf("matter = %+v", it)
			}
		case "core.audit_log":
			if !it.History || it.RecordID != "9" {
				t.Fatalf("history = %+v", it)
			}
		}
	}
}

func TestCarryDiffNoKeyCountsCopies(t *testing.T) {
	saved := CarryData{"m.t": carryTable("m.t", nil, []string{"a"}, "x", "x", "y")}
	restored := CarryData{"m.t": carryTable("m.t", nil, []string{"a"}, "x", "z")}
	items := CarryDiff(saved, restored)
	ops := map[string]int{}
	keys := map[string]bool{}
	for _, it := range items {
		ops[it.Op]++
		keys[it.Key] = true
	}
	if ops[CarryAdded] != 2 || ops[CarryDeleted] != 1 || len(items) != 3 || len(keys) != 3 {
		t.Fatalf("items = %+v", items)
	}
}

func TestCarryUnescape(t *testing.T) {
	cases := map[string]string{
		`plain`:     "plain",
		`a\tb\nc`:   "a\tb\nc",
		`back\\s`:   `back\s`,
		`\101\x42`:  "AB",
		`trailing\`: `trailing\`,
	}
	for in, want := range cases {
		if got := carryUnescape(in); got != want {
			t.Errorf("carryUnescape(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCarryDiffReadsStoreDocuments(t *testing.T) {
	// The practice and billing stores write their documents with Go's field names.
	saved := CarryData{
		"core.practice_records": carryTable("core.practice_records", []string{"kind", "id"}, []string{"kind", "id", "body"},
			`time	t1	{"MatterID":"m7","Minutes":6}`,
			`wall	w1	{"ID":"w1","MatterID":"m7","UserID":"u3"}`),
		"core.matters": carryTable("core.matters", []string{"id"}, []string{"id", "name"}, "m7\tSmith"),
	}
	items := CarryDiff(saved, CarryData{})
	got := map[string]CarryItem{}
	for _, it := range items {
		got[it.RecordID+"@"+it.Table] = it
	}
	if it := got["t1@core.practice_records"]; it.MatterID != "m7" {
		t.Fatalf("time = %+v", it)
	}
	if it := got["w1@core.practice_records"]; it.MatterID != "m7" {
		t.Fatalf("wall = %+v", it)
	}
	if it := got["m7@core.matters"]; !it.History || !it.Mirror {
		t.Fatalf("mirror = %+v", it)
	}
}
