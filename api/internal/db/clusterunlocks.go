package db

import (
	"context"
	"time"
)

// CreateClusterUnlock records that a user just proved who they are, for cluster access.
//
// A table of its own rather than a longer-lived re-authentication grant: those are single
// use, and one that was not could be spent on changing the account's second factor.
func (d *DB) CreateClusterUnlock(ctx context.Context, userID string, expiresAt time.Time) (string, error) {
	if _, err := d.ExecContext(ctx, `DELETE FROM cluster_unlocks WHERE expires_at <= now()`); err != nil {
		return "", err
	}
	var id string
	err := d.QueryRowContext(ctx, `
		INSERT INTO cluster_unlocks (user_id, expires_at) VALUES ($1, $2) RETURNING id`, userID, expiresAt).Scan(&id)
	return id, err
}

// ClusterUnlocked reports whether an unlock is still good for this user. The id is compared
// as text so that a malformed one is simply not found.
func (d *DB) ClusterUnlocked(ctx context.Context, id, userID string) (bool, error) {
	var ok bool
	err := d.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM cluster_unlocks WHERE id::text = $1 AND user_id = $2 AND expires_at > now())`,
		id, userID).Scan(&ok)
	return ok, err
}
