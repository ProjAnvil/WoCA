package relay

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// keyGroupsDDL is schema v2: peer groups. A key belongs to at most one
// group; members of a group may route tunneled requests to each other
// (the X-Woca-Peer forwarding in forward.go) and see each other in the
// A2A peer directory. Personal relay's "one user, several machines"
// shape: mint one key per machine, group them, every member reaches the
// others' /a2a face through the relay.
const keyGroupsDDL = `CREATE TABLE key_groups (
  key_id   INTEGER PRIMARY KEY REFERENCES keys(id),
  group_id TEXT NOT NULL
)`

const keyGroupsIndexDDL = `CREATE INDEX idx_key_groups_group ON key_groups(group_id)`

// ErrNoGroup is the zero-membership answer.
var ErrNoGroup = errors.New("relay: key has no group")

// SetGroup assigns a key to a peer group (empty group removes it).
func (s *KeyStore) SetGroup(ctx context.Context, keyID int64, group string) error {
	if group == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM key_groups WHERE key_id = ?`, keyID)
		if err != nil {
			return fmt.Errorf("relay: ungroup key: %w", err)
		}
		return nil
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO key_groups (key_id, group_id) VALUES (?, ?)
		 ON CONFLICT(key_id) DO UPDATE SET group_id = excluded.group_id`,
		keyID, group)
	if err != nil {
		return fmt.Errorf("relay: group key: %w", err)
	}
	return nil
}

// GroupOf returns the key's group ("" when ungrouped).
func (s *KeyStore) GroupOf(ctx context.Context, keyID int64) (string, error) {
	var group string
	err := s.db.QueryRowContext(ctx, `SELECT group_id FROM key_groups WHERE key_id = ?`, keyID).Scan(&group)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("relay: group of key: %w", err)
	}
	return group, nil
}

// GroupMembers lists the live keys of a group.
func (s *KeyStore) GroupMembers(ctx context.Context, group string) ([]Key, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT k.id, k.name, k.key_hash, k.prefix, k.created_at, k.revoked_at, k.last_used_at
		FROM keys k JOIN key_groups g ON g.key_id = k.id
		WHERE g.group_id = ? AND k.revoked_at IS NULL
		ORDER BY k.name`, group)
	if err != nil {
		return nil, fmt.Errorf("relay: group members: %w", err)
	}
	defer rows.Close()
	return scanKeys(rows)
}

// KeyByUserID resolves a key by its stable public identifier (the UserID
// the directory advertises).
func (s *KeyStore) KeyByUserID(ctx context.Context, userID string) (Key, error) {
	if len(userID) != 8 {
		return Key{}, fmt.Errorf("relay: user id %q is not the 8-hex form", userID)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, key_hash, prefix, created_at, revoked_at, last_used_at
		FROM keys WHERE revoked_at IS NULL`)
	if err != nil {
		return Key{}, fmt.Errorf("relay: scan keys: %w", err)
	}
	defer rows.Close()
	keys, err := scanKeys(rows)
	if err != nil {
		return Key{}, err
	}
	for _, k := range keys {
		if k.UserID() == userID {
			return k, nil
		}
	}
	return Key{}, fmt.Errorf("relay: no key with user id %q", userID)
}

// scanKeys materializes a full-table key scan.
func scanKeys(rows *sql.Rows) ([]Key, error) {
	var out []Key
	for rows.Next() {
		var k Key
		var revoked, lastUsed sql.NullTime
		if err := rows.Scan(&k.ID, &k.Name, &k.KeyHash, &k.Prefix, &k.CreatedAt, &revoked, &lastUsed); err != nil {
			return nil, fmt.Errorf("relay: scan key row: %w", err)
		}
		if revoked.Valid {
			t := revoked.Time
			k.RevokedAt = &t
		}
		if lastUsed.Valid {
			t := lastUsed.Time
			k.LastUsedAt = &t
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// applySchemaV2 upgrades a v1 database with the key_groups tables.
func applySchemaV2(ctx context.Context, tx *sql.Tx) error {
	for _, stmt := range []string{keyGroupsDDL, keyGroupsIndexDDL} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("relay: apply schema v2: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO schema_migrations (version, applied_at) VALUES (2, ?)`, time.Now().Unix()); err != nil {
		return fmt.Errorf("relay: record schema v2: %w", err)
	}
	return nil
}
