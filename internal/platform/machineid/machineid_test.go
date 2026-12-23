package machineid

import (
	"crypto/ed25519"
	"strings"
	"testing"
	"time"
)

func pubOf(priv ed25519.PrivateKey) ed25519.PublicKey {
	return priv.Public().(ed25519.PublicKey)
}

func signWith(priv ed25519.PrivateKey, ch Challenge) []byte {
	return ed25519.Sign(priv, []byte(ch.Nonce))
}

// Given a fresh enrollment token registered in a memory registry, When
// ValidEnrollment and ConsumeEnrollment run, Then the token validates,
// malformed tokens are rejected, the first consumption issues a machine ID
// with the public key bound, and reuse or an unknown hash fails (the
// token is one-time).
func TestEnrollmentTokenLifecycle(t *testing.T) {
	tok, err := NewEnrollmentToken()
	if err != nil {
		t.Fatal(err)
	}
	if !ValidEnrollment(tok) {
		t.Fatalf("token %q rejected", tok)
	}
	if ValidEnrollment("woca_enroll_deadbeef") || ValidEnrollment("wocs_abc") {
		t.Fatal("malformed tokens accepted")
	}

	reg := NewMemRegistry()
	reg.AddEnrollment(HashToken(tok), time.Minute)

	priv, err := GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	pubPEM, err := PublicKeyPEM(pubOf(priv))
	if err != nil {
		t.Fatal(err)
	}
	id, err := reg.ConsumeEnrollment(t.Context(), HashToken(tok), pubPEM, time.Hour)
	if err != nil || id == "" {
		t.Fatalf("consume = %q %v", id, err)
	}
	// One-time: second consumption fails.
	if _, err := reg.ConsumeEnrollment(t.Context(), HashToken(tok), pubPEM, time.Hour); err == nil {
		t.Fatal("enrollment token reused")
	}
	// Unknown token.
	if _, err := reg.ConsumeEnrollment(t.Context(), HashToken("woca_enroll_"+strings.Repeat("0", 64)), pubPEM, time.Hour); err == nil {
		t.Fatal("unknown enrollment accepted")
	}
}

// Given an enrolled machine, When access tokens are issued, renewed, and
// revoked, Then IssueAccess returns a token with a future expiry that
// resolves to the machine ID, renewal rotates it (the old token dies,
// the fresh one resolves), and revoking the bridge instantly kills
// existing tokens and blocks new issues.
func TestAccessTokensAndRevocation(t *testing.T) {
	reg := NewMemRegistry()
	priv, _ := GenerateIdentity()
	pubPEM, _ := PublicKeyPEM(pubOf(priv))
	tok, _ := NewEnrollmentToken()
	reg.AddEnrollment(HashToken(tok), time.Minute)
	id, err := reg.ConsumeEnrollment(t.Context(), HashToken(tok), pubPEM, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	access, exp, err := reg.IssueAccess(t.Context(), id, time.Hour)
	if err != nil || access == "" || exp <= time.Now().UnixMilli() {
		t.Fatalf("issue = %q %d %v", access, exp, err)
	}
	got, err := reg.ResolveAccess(t.Context(), HashToken(access))
	if err != nil || got != id {
		t.Fatalf("resolve = %q %v", got, err)
	}

	// Renewal rotates the token: the old one dies.
	fresh, _, err := reg.RenewAccess(t.Context(), HashToken(access), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.ResolveAccess(t.Context(), HashToken(access)); err == nil {
		t.Fatal("old access token survived renewal")
	}
	if got, err := reg.ResolveAccess(t.Context(), HashToken(fresh)); err != nil || got != id {
		t.Fatalf("renewed resolve = %q %v", got, err)
	}

	// Revocation cascades instantly.
	if err := reg.RevokeBridge(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.ResolveAccess(t.Context(), HashToken(fresh)); err == nil {
		t.Fatal("revoked bridge still resolves")
	}
	if _, _, err := reg.IssueAccess(t.Context(), id, time.Hour); err == nil {
		t.Fatal("revoked bridge issued a token")
	}
}

// Given an enrollment token registered with a negative TTL, When
// ConsumeEnrollment runs, Then the already-expired token is rejected.
func TestExpiredEnrollmentRejected(t *testing.T) {
	reg := NewMemRegistry()
	tok, _ := NewEnrollmentToken()
	reg.AddEnrollment(HashToken(tok), -time.Second) // already expired
	priv, _ := GenerateIdentity()
	pubPEM, _ := PublicKeyPEM(pubOf(priv))
	if _, err := reg.ConsumeEnrollment(t.Context(), HashToken(tok), pubPEM, time.Hour); err == nil {
		t.Fatal("expired enrollment accepted")
	}
}

// Given an Ed25519 key pair and a challenge, When the nonce is signed and
// verified, Then a correct signature passes while a signature over a
// different nonce or an expired challenge fails.
func TestChallengeSignVerify(t *testing.T) {
	priv, _ := GenerateIdentity()
	ch := NewChallenge(time.Minute)
	sig := signWith(priv, ch)
	if !VerifyChallenge(pubOf(priv), ch, sig) {
		t.Fatal("valid signature rejected")
	}
	if VerifyChallenge(pubOf(priv), NewChallenge(time.Minute), sig) {
		t.Fatal("wrong nonce accepted")
	}
	expired := NewChallenge(-time.Second)
	if VerifyChallenge(pubOf(priv), expired, signWith(priv, expired)) {
		t.Fatal("expired challenge accepted")
	}
}

// Given a generated public key, When it is encoded with PublicKeyPEM and
// decoded with ParsePublicKeyPEM, Then the same key comes back and junk
// PEM input is rejected.
func TestPublicKeyPEMRoundTrip(t *testing.T) {
	priv, _ := GenerateIdentity()
	pubPEM, err := PublicKeyPEM(pubOf(priv))
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParsePublicKeyPEM(pubPEM)
	if err != nil || !back.Equal(pubOf(priv)) {
		t.Fatalf("round trip = %v %v", back, err)
	}
	if _, err := ParsePublicKeyPEM([]byte("junk")); err == nil {
		t.Fatal("junk PEM accepted")
	}
}

// Given equal and differing strings, When ConstantTimeEqual compares
// them, Then it reports true and false respectively.
func TestConstantTimeEqual(t *testing.T) {
	if ConstantTimeEqual("aa", "aa") != true || ConstantTimeEqual("aa", "ab") {
		t.Fatal("constant-time compare misbehaves")
	}
}

var _ ed25519.PublicKey // pin the import
