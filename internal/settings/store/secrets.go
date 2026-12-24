// secrets.go is the store's encrypted-secret half: SetSecret/GetSecret
// over the AES-GCM secrets table plus the generic upsert beneath them.
// Plain settings live in load.go; the store core in store.go.
package store

import (
	"fmt"

	"github.com/projanvil/woca/internal/wocadb"
)

// SetSecret encrypts value and stores it under name. An empty value removes
// the secret.
func (s *Store) SetSecret(name, value string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("settings: store disabled")
	}
	if value == "" {
		_, err := s.db.Exec(s.q(`DELETE FROM secrets WHERE name = ?`), name)
		return err
	}
	ct, err := s.crypto.Encrypt(value)
	if err != nil {
		return err
	}
	switch s.db.Dialect {
	case wocadb.DialectPostgres:
		_, err = s.db.Exec(`INSERT INTO secrets (name, ciphertext, updated_at) VALUES ($1, $2, $3)
			ON CONFLICT (name) DO UPDATE SET ciphertext = EXCLUDED.ciphertext, updated_at = EXCLUDED.updated_at`,
			name, ct, wocadb.Now())
	default:
		_, err = s.db.Exec(`INSERT INTO secrets (name, ciphertext, updated_at) VALUES (?, ?, ?)
			ON CONFLICT(name) DO UPDATE SET ciphertext = excluded.ciphertext, updated_at = excluded.updated_at`,
			name, ct, wocadb.Now())
	}
	return err
}

// GetSecret decrypts and returns the secret under name ("" when absent).
func (s *Store) GetSecret(name string) string {
	if s == nil || s.db == nil {
		return ""
	}
	var ct []byte
	err := s.db.QueryRow(s.q(`SELECT ciphertext FROM secrets WHERE name = ?`), name).Scan(&ct)
	if err != nil {
		return ""
	}
	v, err := s.crypto.Decrypt(ct)
	if err != nil {
		return ""
	}
	return v
}

// HasSecret reports whether a secret is stored under name.
func (s *Store) HasSecret(name string) bool {
	if s == nil || s.db == nil {
		return false
	}
	var one int
	return s.db.QueryRow(s.q(`SELECT 1 FROM secrets WHERE name = ?`), name).Scan(&one) == nil
}

// SecretNames lists stored secret names (values are never exposed).
func (s *Store) SecretNames() []string {
	if s == nil || s.db == nil {
		return nil
	}
	rows, err := s.db.Query(`SELECT name FROM secrets ORDER BY name`)
	if err != nil {
		return nil
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// put upserts a row using the driver's placeholder style.
func (s *Store) put(table, keyCol, key, value string) error {
	var err error
	switch s.db.Dialect {
	case wocadb.DialectPostgres:
		_, err = s.db.Exec(
			fmt.Sprintf(`INSERT INTO %s (%s, value, updated_at) VALUES ($1, $2, $3)
				ON CONFLICT (%s) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`, table, keyCol, keyCol),
			key, value, wocadb.Now())
	default:
		_, err = s.db.Exec(
			fmt.Sprintf(`INSERT INTO %s (%s, value, updated_at) VALUES (?, ?, ?)
				ON CONFLICT(%s) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, table, keyCol, keyCol),
			key, value, wocadb.Now())
	}
	return err
}
