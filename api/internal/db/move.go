package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Moving Vesta to another database: checking one, copying into it, and keeping track of a
// move under way.

// Settings about the database itself. Neither is copied, nor part of a backup.
const (
	settingDatabaseMove  = "database.move"
	settingDatabaseProbe = "database.probe"
)

// ConnInfo is a connection URL without its password.
type ConnInfo struct {
	Host     string `json:"host"`
	Port     string `json:"port"`
	Database string `json:"database"`
	User     string `json:"user"`
	SSLMode  string `json:"sslMode"`
}

var errBadURL = errors.New("that is not a PostgreSQL URL like postgres://user:password@host:5432/name; special characters in the password have to be percent-encoded")

// ParseURL checks a connection URL and describes it. Its errors never repeat the URL, which
// holds a password. An unsupported option still leaves it described.
func ParseURL(raw string) (string, ConnInfo, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() == "" ||
		u.User == nil || u.User.Username() == "" || len(u.Path) < 2 || strings.Contains(u.Path[1:], "/") {
		return "", ConnInfo{}, errBadURL
	}
	query := u.Query()
	info := ConnInfo{Host: u.Hostname(), Port: u.Port(), Database: u.Path[1:], User: u.User.Username(), SSLMode: query.Get("sslmode")}
	if info.Port == "" {
		info.Port = "5432"
	}
	if info.SSLMode == "" {
		info.SSLMode = "require"
	}
	// Some providers put this in the URL they hand out, and the driver does not know it.
	query.Del("channel_binding")
	for key := range query {
		switch key {
		case "sslmode", "connect_timeout", "application_name", "search_path", "binary_parameters":
		default:
			return "", info, fmt.Errorf("the option %q in the URL is not supported", key)
		}
	}
	if query.Get("connect_timeout") == "" {
		// Without one, an address that swallows packets holds a request up for minutes.
		query.Set("connect_timeout", "10")
	}
	u.RawQuery = query.Encode()
	return u.String(), info, nil
}

// What a database was found to hold.
const (
	TargetSame  = "same"  // the one in use, reached another way
	TargetEmpty = "empty" // nothing of Vesta's
	TargetVesta = "vesta" // another Vesta's data, or an earlier copy of this one's
)

type Inspection struct {
	State   string `json:"state"`
	Version string `json:"version"`
	Users   int    `json:"users"`
	// Admin says whether the user asking is an admin there too, and so would not be locked
	// out by switching to it.
	Admin bool `json:"admin"`
}

const minServerVersion = 130000

// Inspect connects to another database and reports what is in it, changing nothing there.
func (d *DB) Inspect(ctx context.Context, address, userID string) (Inspection, error) {
	var out Inspection
	other, err := sql.Open("postgres", address)
	if err != nil {
		return out, errBadURL
	}
	defer other.Close()

	var number int
	var maySchema, mayDatabase, hasExtension bool
	if err := other.QueryRowContext(ctx, `SELECT current_setting('server_version'), current_setting('server_version_num')::int,
		COALESCE(has_schema_privilege(current_schema(), 'CREATE'), false), has_database_privilege(current_database(), 'CREATE'),
		EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'pgcrypto')`).
		Scan(&out.Version, &number, &maySchema, &mayDatabase, &hasExtension); err != nil {
		return out, fmt.Errorf("could not connect: %w", err)
	}
	if number < minServerVersion {
		return out, fmt.Errorf("the server runs PostgreSQL %s, and Vesta needs 13 or newer", out.Version)
	}

	found := 0
	if err := other.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.tables
		WHERE table_schema = current_schema() AND table_name = ANY(string_to_array($1, ','))`, strings.Join(tableNames(), ",")).Scan(&found); err != nil {
		return out, err
	}
	if found == 0 {
		if !maySchema || (!mayDatabase && !hasExtension) {
			return out, errors.New("the user may not create tables there: make it the owner of the database")
		}
		out.State = TargetEmpty
		return out, nil
	}
	if found < len(tableNames()) {
		// Fewer than all is what an older Vesta leaves, or another program with a table of
		// the same name.
		var ours bool
		if err := other.QueryRowContext(ctx, `SELECT to_regclass('instance_settings') IS NOT NULL AND to_regclass('users') IS NOT NULL`).Scan(&ours); err != nil {
			return out, err
		}
		if !ours {
			return out, errors.New("another program already uses that database, with tables Vesta needs the names of: create an empty one")
		}
	}
	if err := other.QueryRowContext(ctx, `SELECT count(*), COALESCE(bool_or(id::text = $1 AND role = 'admin'), false) FROM users`, userID).
		Scan(&out.Users, &out.Admin); err != nil {
		return out, err
	}

	// Two addresses can lead to one database. A mark left in this one tells.
	mark := fmt.Sprintf("%d", time.Now().UnixNano())
	if err := d.SetSetting(ctx, settingDatabaseProbe, mark, ""); err != nil {
		return out, err
	}
	defer func() { _ = d.DeleteSetting(context.WithoutCancel(ctx), settingDatabaseProbe) }()
	var seen string
	err = other.QueryRowContext(ctx, `SELECT value FROM instance_settings WHERE key = $1`, settingDatabaseProbe).Scan(&seen)
	switch {
	case err == nil && seen == mark:
		out.State = TargetSame
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return out, err
	case out.Users == 0:
		out.State = TargetEmpty
	default:
		out.State = TargetVesta
	}
	return out, nil
}

var createTable = regexp.MustCompile(`(?m)^CREATE TABLE IF NOT EXISTS (\w+)`)

// tableNames lists every table, each after the ones it refers to: the schema could not be
// created in any other order.
func tableNames() []string {
	var out []string
	for _, m := range createTable.FindAllStringSubmatch(schema, -1) {
		out = append(out, m[1])
	}
	return out
}

// Clear empties every table.
func (d *DB) Clear(ctx context.Context) error {
	_, err := d.ExecContext(ctx, "TRUNCATE "+strings.Join(tableNames(), ", "))
	return err
}

const copyBatch = 200

// CopyTo copies every table into target, all or nothing, as they were at one moment. The
// target must have the schema and no users.
func (d *DB) CopyTo(ctx context.Context, target *DB) (int, error) {
	from, err := d.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return 0, err
	}
	defer from.Rollback()
	to, err := target.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer to.Rollback()

	// Values travel as text, so both ends have to write dates the same way.
	for _, tx := range []*sql.Tx{from, to} {
		if _, err := tx.ExecContext(ctx, "SET LOCAL datestyle = 'ISO, YMD'"); err != nil {
			return 0, err
		}
	}

	tables := tableNames()
	if _, err := to.ExecContext(ctx, "LOCK TABLE "+strings.Join(tables, ", ")+" IN ACCESS EXCLUSIVE MODE"); err != nil {
		return 0, err
	}
	var users int
	if err := to.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&users); err != nil {
		return 0, err
	}
	if users > 0 {
		return 0, errors.New("the new database is no longer empty")
	}
	// Left by an attempt that got as far as creating the tables.
	if _, err := to.ExecContext(ctx, "TRUNCATE "+strings.Join(tables, ", ")); err != nil {
		return 0, err
	}

	total := 0
	for _, table := range tables {
		n, err := copyTable(ctx, from, to, table)
		if err != nil {
			return 0, fmt.Errorf("copying %s: %w", table, err)
		}
		total += n
	}
	if _, err := to.ExecContext(ctx, `DELETE FROM instance_settings WHERE key LIKE 'database.%'`); err != nil {
		return 0, err
	}
	return total, to.Commit()
}

func copyTable(ctx context.Context, from, to *sql.Tx, table string) (int, error) {
	theirs, err := columnsOf(ctx, from, table)
	if err != nil {
		return 0, err
	}
	ours, err := columnsOf(ctx, to, table)
	if err != nil {
		return 0, err
	}
	// Installs of different ages can differ by a column. One missing from the source gets
	// its default, so it must not be named here.
	var columns, reading, writing, shape, counters []string
	for name, column := range ours {
		if _, ok := theirs[name]; !ok {
			continue
		}
		quoted := `"` + name + `"`
		columns = append(columns, quoted)
		reading = append(reading, quoted+"::text")
		writing = append(writing, quoted+`::"`+column.kind+`"`)
		shape = append(shape, quoted+" text")
		if column.counter {
			counters = append(counters, name)
		}
	}
	// As text, because JSON alone cannot tell an empty column from one holding a JSON null.
	if _, err := from.ExecContext(ctx, "DECLARE moving NO SCROLL CURSOR FOR SELECT row_to_json(t)::text FROM (SELECT "+
		strings.Join(reading, ", ")+" FROM "+table+") t"); err != nil {
		return 0, err
	}
	insert := "INSERT INTO " + table + " (" + strings.Join(columns, ", ") + ") SELECT " + strings.Join(writing, ", ") +
		" FROM json_to_recordset($1::json) AS t(" + strings.Join(shape, ", ") + ")"
	total := 0
	for {
		batch, err := fetchBatch(ctx, from)
		if err != nil {
			return 0, err
		}
		if len(batch) == 0 {
			break
		}
		res, err := to.ExecContext(ctx, insert, "["+strings.Join(batch, ",")+"]")
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); int(n) != len(batch) {
			return 0, fmt.Errorf("%d of %d rows arrived", n, len(batch))
		}
		total += len(batch)
	}
	if _, err := from.ExecContext(ctx, "CLOSE moving"); err != nil {
		return 0, err
	}
	for _, name := range counters {
		if _, err := to.ExecContext(ctx, `SELECT setval(pg_get_serial_sequence($1, $2), COALESCE((SELECT max("`+name+`") FROM `+table+`), 0) + 1, false)`, table, name); err != nil {
			return 0, err
		}
	}
	return total, nil
}

type column struct {
	kind    string
	counter bool // counts up by itself
}

func columnsOf(ctx context.Context, tx *sql.Tx, table string) (map[string]column, error) {
	rows, err := tx.QueryContext(ctx, `SELECT column_name, udt_name, COALESCE(column_default, '') LIKE 'nextval(%' FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = $1 AND is_generated = 'NEVER'`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]column{}
	for rows.Next() {
		var name string
		var c column
		if err := rows.Scan(&name, &c.kind, &c.counter); err != nil {
			return nil, err
		}
		out[name] = c
	}
	return out, rows.Err()
}

func fetchBatch(ctx context.Context, tx *sql.Tx) ([]string, error) {
	rows, err := tx.QueryContext(ctx, fmt.Sprintf("FETCH %d FROM moving", copyBatch))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// States of a move.
const (
	MoveCopying    = "copying"
	MoveRestarting = "restarting"
	MoveDone       = "done"
	MoveFailed     = "failed"
)

// Move is the current or last move to another database. It is kept in the database, so that
// every API replica knows about it.
type Move struct {
	State   string `json:"state"`
	Host    string `json:"host"`
	Message string `json:"message,omitempty"`
	// Frozen refuses changes, which would be made here and be missing over there.
	Frozen bool `json:"frozen"`
	// Until ends a move whose process died, so that it cannot freeze Vesta for good.
	Until time.Time `json:"until"`
}

func (m *Move) Running() bool {
	return m != nil && (m.State == MoveCopying || m.State == MoveRestarting) && time.Now().Before(m.Until)
}

// GetMove returns the current or last move, or nil if there never was one.
func (d *DB) GetMove(ctx context.Context) (*Move, error) {
	raw, err := d.GetSetting(ctx, settingDatabaseMove)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m Move
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, err
	}
	if !m.Running() {
		switch m.State {
		case MoveCopying:
			m.State, m.Message = MoveFailed, "it was interrupted; Vesta still uses the database it had"
		case MoveRestarting:
			// Vesta moved away and has since been pointed back here.
			return nil, nil
		}
	}
	return &m, nil
}

func (d *DB) SetMove(ctx context.Context, m Move) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return d.SetSetting(ctx, settingDatabaseMove, string(raw), "")
}

// StartMove records a new move, unless one is under way.
func (d *DB) StartMove(ctx context.Context, m Move) (bool, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, settingDatabaseMove); err != nil {
		return false, err
	}
	// Read outside the transaction: only the holder of the lock writes a new move.
	current, err := d.GetMove(ctx)
	if err != nil || current.Running() {
		return false, err
	}
	if err := d.SetMove(ctx, m); err != nil {
		return false, err
	}
	return true, tx.Commit()
}
