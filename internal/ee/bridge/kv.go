// kv.go is the bridge's settings-backed persistence pair: LocalKV (the
// plain settings rows the edge.* channel state lives in) and
// settingsPersist (the gateway stateFile adapter over them — the same
// state the legacy bridge-gateway.json file migrated from).

package bridge

import (
	"fmt"

	settingsstore "github.com/projanvil/woca/internal/settings/store"
	"github.com/projanvil/woca/internal/wocadb"
)

const (
	KeyEdgeURL         = "edge.url"
	KeyEdgeToken       = "edge.enroll_token"
	KeyEdgeBridgeID    = "edge.bridge_id"
	KeyEdgeAccess      = "edge.access_token"
	KeyEdgeAccessExp   = "edge.access_expires_at"
	KeyEdgeSPKIPin     = "edge.spki_pin"
	SecretEdgeIdentity = "bridge.edge.private_key"
)

// LocalKV reads and writes the bridge-local edge.* keys on the shared
// settings table.
type LocalKV struct{ db *wocadb.DB }

// NewLocalKV builds the local-settings accessor.
func NewLocalKV(db *wocadb.DB) *LocalKV { return &LocalKV{db: db} }

func (kv *LocalKV) ph(i int) string { return kv.db.Dialect.Placeholder(i) }

// Get returns one local setting ("" when unset).
func (kv *LocalKV) Get(key string) string {
	var v string
	_ = kv.db.QueryRow(`SELECT value FROM settings WHERE key = `+kv.ph(0), key).Scan(&v)
	return v
}

// Set upserts one local setting.
func (kv *LocalKV) Set(key, value string) error {
	_, err := kv.db.Exec(
		`INSERT INTO settings (key, value, updated_at) VALUES (`+kv.ph(0)+`, `+kv.ph(1)+`, `+kv.ph(2)+`)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, wocadb.Now())
	return err
}

// Delete removes one local setting.
func (kv *LocalKV) Delete(key string) error {
	_, err := kv.db.Exec(`DELETE FROM settings WHERE key = `+kv.ph(0), key)
	return err
}

// settingsPersist adapts the settings database to the gateway client's
// StatePersist: identity + token in the settings table, private key in
// the encrypted secrets store.
type settingsPersist struct {
	kv *LocalKV
	st *settingsstore.Store
}

// Load reads the persisted machine identity.
func (p *settingsPersist) Load() (stateFile, error) {
	var st stateFile
	st.BridgeID = p.kv.Get(KeyEdgeBridgeID)
	if key := p.st.GetSecret(SecretEdgeIdentity); key != "" {
		st.PrivateKey = []byte(key)
		if len(st.PrivateKey) != ed25519PrivateKeySize {
			return stateFile{}, fmt.Errorf("bridge: gateway state: bad key size")
		}
	}
	st.AccessToken = p.kv.Get(KeyEdgeAccess)
	if v := p.kv.Get(KeyEdgeAccessExp); v != "" {
		_, _ = fmt.Sscanf(v, "%d", &st.AccessExpiry)
	}
	return st, nil
}

// Save persists the machine identity.
func (p *settingsPersist) Save(st stateFile) error {
	if err := p.kv.Set(KeyEdgeBridgeID, st.BridgeID); err != nil {
		return err
	}
	if err := p.st.SetSecret(SecretEdgeIdentity, string(st.PrivateKey)); err != nil {
		return err
	}
	if err := p.kv.Set(KeyEdgeAccess, st.AccessToken); err != nil {
		return err
	}
	return p.kv.Set(KeyEdgeAccessExp, fmt.Sprintf("%d", st.AccessExpiry))
}
