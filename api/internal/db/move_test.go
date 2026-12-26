package db

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestParseURL(t *testing.T) {
	address, info, err := ParseURL(" postgresql://me:p%40ss@db.test/vesta?sslmode=verify-full&channel_binding=require\n")
	if err != nil || info != (ConnInfo{"db.test", "5432", "vesta", "me", "verify-full"}) {
		t.Fatalf("%+v %v", info, err)
	}
	if strings.Contains(address, "channel_binding") || !strings.Contains(address, "p%40ss") || !strings.Contains(address, "connect_timeout=10") {
		t.Error(address)
	}
	for _, bad := range []string{"", "mysql://a:b@h/d", "postgres://h/d", "postgres://a:hunter2@h", "postgres://a:hunter2@h/", "postgres://a:hun%ter2@h/d", "host=h user=a password=hunter2", "postgres://a:hunter2@h/d?sslrootcert=/etc/passwd"} {
		_, _, err := ParseURL(bad)
		if err == nil {
			t.Errorf("%q accepted", bad)
		} else if strings.Contains(err.Error(), "ter2") {
			t.Errorf("the error repeats the password: %v", err)
		}
	}
}

// emptyDatabase creates a database next to the test one.
func emptyDatabase(t *testing.T) string {
	t.Helper()
	base := os.Getenv("VESTA_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("set VESTA_TEST_DATABASE_URL to run this against a throwaway Postgres")
	}
	admin, err := sql.Open("postgres", base)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("vesta_move_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec("DROP DATABASE " + name + " WITH (FORCE)")
		admin.Close()
	})
	u, _ := url.Parse(base)
	u.Path = "/" + name
	return u.String()
}

func opened(t *testing.T, address string) *DB {
	t.Helper()
	d, err := New(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func contents(t *testing.T, d *DB, table string) string {
	t.Helper()
	var out sql.NullString
	if err := d.QueryRow("SELECT string_agg(v, E'\n' ORDER BY v) FROM (SELECT row_to_json(t)::text || t::text AS v FROM " + table + " t WHERE t::text NOT LIKE '%database.%') x").Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out.String
}

func TestCopyTo(t *testing.T) {
	ctx := context.Background()
	fromAddress, toAddress := emptyDatabase(t), emptyDatabase(t)
	from := opened(t, fromAddress)
	inspect := func(address, user string) Inspection {
		t.Helper()
		got, err := from.Inspect(ctx, address, user)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := inspect(toAddress, ""); got.State != TargetEmpty || got.Version == "" {
		t.Errorf("empty: %+v", got)
	}

	if _, err := from.Exec(`
		INSERT INTO users (email, username, password_hash, role, created_at) VALUES
			('a@x.test', 'a', 'h', 'admin', '2024-03-01 10:11:12.123456+05'), ('b@x.test', E'b\n"\\ é', 'h', 'viewer', now());
		INSERT INTO audit_log (user_id, action, resource_type) SELECT id, 'x' || n, 'app' FROM users, generate_series(1, 300) n`); err != nil {
		t.Fatal(err)
	}
	fillEveryTable(t, from)
	var admin string
	if err := from.QueryRow(`SELECT id FROM users WHERE username = 'a'`).Scan(&admin); err != nil {
		t.Fatal(err)
	}
	if err := from.SetMove(ctx, Move{State: MoveCopying, Until: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if got := inspect(fromAddress+"&application_name=other", admin); got.State != TargetSame || !got.Admin {
		t.Errorf("same: %+v", got)
	}

	to := opened(t, toAddress)
	rows, err := from.CopyTo(ctx, to)
	if err != nil {
		t.Fatal(err)
	}
	if rows < 600 {
		t.Errorf("%d rows", rows)
	}
	for _, table := range tableNames() {
		want := contents(t, from, table)
		if want == "" {
			t.Errorf("%s was empty, so copying it is untested", table)
		}
		if got := contents(t, to, table); got != want {
			t.Errorf("%s differs:\n%.300s\n%.300s", table, got, want)
		}
	}
	if m, err := to.GetMove(ctx); err != nil || m != nil {
		t.Errorf("the move was copied: %+v %v", m, err)
	}
	var last, next int64
	if err := to.QueryRow(`SELECT max(id), nextval(pg_get_serial_sequence('cost_samples', 'id')) FROM cost_samples`).Scan(&last, &next); err != nil || next != last+1 {
		t.Errorf("next id %d after %d: %v", next, last, err)
	}

	if got := inspect(toAddress, admin); got.State != TargetVesta || got.Users != 2 || !got.Admin {
		t.Errorf("copy: %+v", got)
	}
	if got := inspect(toAddress, "someone else"); got.Admin {
		t.Error("a stranger passes for an admin")
	}
	if _, err := from.CopyTo(ctx, to); err == nil {
		t.Error("copied over existing data")
	}
	if err := to.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	if got := inspect(toAddress, admin); got.State != TargetEmpty {
		t.Errorf("cleared: %+v", got)
	}
	if _, err := from.CopyTo(ctx, to); err != nil {
		t.Errorf("a second attempt: %v", err)
	}
}

// fillEveryTable adds a row to each table that has none, with a value in every column.
func fillEveryTable(t *testing.T, d *DB) {
	t.Helper()
	for _, table := range tableNames() {
		var n int
		if err := d.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			continue
		}
		rows, err := d.Query(`SELECT c.column_name, c.udt_name, COALESCE(c.column_default, ''),
			COALESCE((SELECT f.confrelid::regclass::text FROM pg_constraint f JOIN pg_attribute a ON a.attrelid = f.conrelid AND a.attnum = f.conkey[1]
				WHERE f.contype = 'f' AND f.conrelid = $1::text::regclass AND a.attname = c.column_name LIMIT 1), ''),
			COALESCE((SELECT substring(pg_get_constraintdef(k.oid) FROM '''([^'']*)''::') FROM pg_constraint k JOIN pg_attribute a ON a.attrelid = k.conrelid AND a.attnum = k.conkey[1]
				WHERE k.contype = 'c' AND k.conrelid = $1::text::regclass AND a.attname = c.column_name LIMIT 1), '')
			FROM information_schema.columns c WHERE c.table_schema = 'public' AND c.table_name = $1::text`, table)
		if err != nil {
			t.Fatal(err)
		}
		var names, values []string
		for rows.Next() {
			var name, kind, def, parent, allowed string
			if err := rows.Scan(&name, &kind, &def, &parent, &allowed); err != nil {
				t.Fatal(err)
			}
			value := map[string]string{
				"uuid": "gen_random_uuid()", "text": `E'x\n"\\ é'`, "varchar": "'x'", "timestamptz": "now()", "bool": "true", "jsonb": "'null'", "json": "'null'",
				"int2": "7", "int4": "7", "int8": "7", "float8": "0.1::float8 + 0.2::float8", "numeric": "1.10", "bytea": `'\x00ff5c'`, "_text": `ARRAY['a,b', '"', '']`,
				"date": "now()::date", "inet": "'10.0.0.1'",
			}[kind]
			switch {
			case strings.HasPrefix(def, "nextval"):
				continue
			case parent != "":
				value = "(SELECT id FROM " + parent + " LIMIT 1)"
			case allowed != "":
				value = "'" + allowed + "'"
			case value == "":
				t.Fatalf("%s.%s: no sample for %s", table, name, kind)
			}
			names, values = append(names, `"`+name+`"`), append(values, value)
		}
		rows.Close()
		if _, err := d.Exec("INSERT INTO " + table + " (" + strings.Join(names, ", ") + ") VALUES (" + strings.Join(values, ", ") + ")"); err != nil {
			t.Fatalf("filling %s: %v", table, err)
		}
	}
}

func TestInspectRefuses(t *testing.T) {
	ctx, address := context.Background(), emptyDatabase(t)
	from := opened(t, emptyDatabase(t))
	other, err := sql.Open("postgres", address)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := other.Exec(`CREATE TABLE users (id INT)`); err != nil {
		t.Fatal(err)
	}
	if got, err := from.Inspect(ctx, address, ""); err == nil {
		t.Errorf("another program's database passes as %+v", got)
	}
	if _, err := other.Exec(`DROP TABLE users; DROP ROLE IF EXISTS vesta_move_guest; CREATE ROLE vesta_move_guest LOGIN PASSWORD 'g'`); err != nil {
		t.Fatal(err)
	}
	defer other.Exec(`DROP ROLE vesta_move_guest`)
	u, _ := url.Parse(address)
	u.User = url.UserPassword("vesta_move_guest", "g")
	if got, err := from.Inspect(ctx, u.String(), ""); err == nil || !strings.Contains(err.Error(), "create tables") {
		t.Errorf("%+v %v", got, err)
	}
}

func TestMoveStates(t *testing.T) {
	d, ctx := opened(t, emptyDatabase(t)), context.Background()
	soon, past := time.Now().Add(time.Hour), time.Now().Add(-time.Second)
	if ok, err := d.StartMove(ctx, Move{State: MoveCopying, Frozen: true, Until: soon}); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, _ := d.StartMove(ctx, Move{State: MoveCopying, Until: soon}); ok {
		t.Error("two moves at once")
	}
	for state, want := range map[string]string{MoveCopying: MoveFailed, MoveRestarting: "", MoveDone: MoveDone} {
		if err := d.SetMove(ctx, Move{State: state, Until: past}); err != nil {
			t.Fatal(err)
		}
		m, err := d.GetMove(ctx)
		got := ""
		if m != nil {
			got = m.State
		}
		if err != nil || got != want || m.Running() {
			t.Errorf("%s: %+v %v", state, m, err)
		}
	}
	if ok, _ := d.StartMove(ctx, Move{State: MoveCopying, Until: soon}); !ok {
		t.Error("an old move blocks a new one")
	}
}
