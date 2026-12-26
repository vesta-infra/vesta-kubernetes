package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// backupTables are the tables a backup carries, parents before the rows that refer to them.
//
// Left out on purpose: history (audit log, builds, deliveries, notifications sent, cost
// samples), anything short-lived (sessions, invites, resets), and what the monitors rebuild
// by looking at the cluster.
var backupTables = []struct {
	name  string
	where string
	// signIn marks a user's own second factors, which are not added to an account that
	// already exists on the target: it has its own.
	signIn bool
}{
	{name: "users"},
	{name: "teams"},
	{name: "team_members"},
	{name: "api_tokens"},
	{name: "user_mfa_totp", where: "confirmed_at IS NOT NULL", signIn: true},
	{name: "user_webauthn_credentials", signIn: true},
	{name: "user_mfa_backup_codes", signIn: true},
	{name: "project_members"},
	{name: "project_env_members"},
	{name: "git_connections"},
	{name: "config_sources"},
	{name: "notification_channels"},
	{name: "alert_rules"},
	{name: "scheduled_deployments", where: "status = 'pending'"},
	// What the update check found is about this installation.
	// The trusted proxies are addresses in this cluster's own network. Elsewhere they could
	// be anyone's.
	{name: "instance_settings", where: "key NOT LIKE 'update.%' AND key NOT LIKE 'database.%' AND key <> '" + SettingTrustedProxies + "'"},
}

// ExportTables reads every row a backup carries, all from the same moment.
func (d *DB) ExportTables(ctx context.Context) (map[string][]map[string]interface{}, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	out := map[string][]map[string]interface{}{}
	for _, t := range backupTables {
		query := "SELECT row_to_json(t) FROM " + t.name + " t"
		if t.where != "" {
			query += " WHERE " + t.where
		}
		rows, err := tx.QueryContext(ctx, query)
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", t.name, err)
		}
		for rows.Next() {
			var raw []byte
			var row map[string]interface{}
			if err := rows.Scan(&raw); err != nil {
				rows.Close()
				return nil, fmt.Errorf("reading %s: %w", t.name, err)
			}
			if err := json.Unmarshal(raw, &row); err != nil {
				rows.Close()
				return nil, fmt.Errorf("reading %s: %w", t.name, err)
			}
			out[t.name] = append(out[t.name], row)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", t.name, err)
		}
	}
	return out, nil
}

// TableResult counts what happened to one table's rows.
type TableResult struct {
	Table             string
	Created, Existing int
}

// ImportTables adds a backup's rows, all or none, and never changes one that is there.
//
// A user in the backup who already has an account here, by email or username, keeps the
// account here, and everything belonging to them is attached to it. That is the usual case
// for whoever set up the new installation. With preview nothing is kept.
//
// It also returns the ids of users whose accounts were added.
func (d *DB) ImportTables(ctx context.Context, tables map[string][]map[string]interface{}, preview bool) ([]TableResult, map[string]bool, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()

	// Ids in the backup that stand for a row already here under another id.
	same := map[string]string{}
	added := map[string]bool{}
	var results []TableResult

	for _, t := range backupTables {
		res := TableResult{Table: t.name}
		for _, row := range tables[t.name] {
			id, _ := row["id"].(string)
			existing := ""
			switch t.name {
			case "users":
				err = tx.QueryRowContext(ctx, `SELECT id FROM users WHERE id::text = $1 OR lower(email) = lower($2) OR lower(username) = lower($3)
					ORDER BY id::text = $1 DESC, lower(email) = lower($2) DESC LIMIT 1`, id, row["email"], row["username"]).Scan(&existing)
			case "teams":
				err = tx.QueryRowContext(ctx, `SELECT id FROM teams WHERE id::text = $1 OR name = $2 LIMIT 1`, id, row["name"]).Scan(&existing)
			case "scheduled_deployments":
				// One that has come due meanwhile would run the moment it is restored.
				at, perr := time.Parse(time.RFC3339, fmt.Sprint(row["scheduled_at"]))
				if perr != nil || !at.After(time.Now()) {
					continue
				}
			}
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, nil, fmt.Errorf("looking up %s: %w", t.name, err)
			}
			if existing != "" {
				same[id] = existing
				res.Existing++
				continue
			}

			if t.signIn && !added[fmt.Sprint(row["user_id"])] {
				res.Existing++
				continue
			}
			for _, col := range []string{"user_id", "team_id", "updated_by"} {
				if v, _ := row[col].(string); same[v] != "" {
					row[col] = same[v]
				}
			}
			raw, err := json.Marshal(row)
			if err != nil {
				return nil, nil, err
			}
			// The table name comes from the list above, never from the file.
			r, err := tx.ExecContext(ctx, "INSERT INTO "+t.name+" SELECT * FROM json_populate_record(NULL::"+t.name+", $1::json) ON CONFLICT DO NOTHING", string(raw))
			if err != nil {
				return nil, nil, fmt.Errorf("restoring %s: %w", t.name, err)
			}
			if n, _ := r.RowsAffected(); n == 0 {
				res.Existing++
				continue
			}
			res.Created++
			if t.name == "users" {
				added[id] = true
			}
		}
		results = append(results, res)
	}
	if preview {
		return results, added, nil
	}
	return results, added, tx.Commit()
}
