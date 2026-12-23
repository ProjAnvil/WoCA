package authz

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/projanvil/woca/engine/platform/tenancy"
)

// Given the local authorizer, When Authorize runs, Then nil scopes (the
// personal-mode local context) grant everything, a granted scope passes,
// and a missing or empty scope set is denied with ErrForbidden.
func TestLocal(t *testing.T) {
	a := NewLocal()
	if a == nil {
		t.Fatal("NewLocal() returned nil")
	}
	var _ Authorizer = a

	tests := []struct {
		name    string
		tc      tenancy.Context
		scope   string
		wantErr bool
	}{
		{
			name:  "nil scopes grants everything (personal mode)",
			tc:    tenancy.Local(),
			scope: ScopeSettingsWrite,
		},
		{
			name:  "granted scope",
			tc:    tenancy.Context{TenantID: "t", Scopes: []string{ScopeRunsRead, ScopeRunsWrite}},
			scope: ScopeRunsWrite,
		},
		{
			name:    "missing scope",
			tc:      tenancy.Context{TenantID: "t", Scopes: []string{ScopeRunsRead}},
			scope:   ScopeRunsWrite,
			wantErr: true,
		},
		{
			name:    "empty scope set denies",
			tc:      tenancy.Context{TenantID: "t", Scopes: []string{}},
			scope:   ScopeRunsRead,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := a.Authorize(t.Context(), tt.tc, tt.scope)
			if tt.wantErr {
				if !errors.Is(err, ErrForbidden) {
					t.Fatalf("Authorize error = %v, want ErrForbidden", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Authorize returned error: %v", err)
			}
		})
	}
}

// Given the role-to-scope mapping, When ScopesForRole is consulted, Then
// member and viewer scopes are subsets of admin, viewer holds no write
// scope, member covers the interactive surfaces (settings/plugins read,
// plugins write) but not settings:write, and an unknown role yields nil
// (default deny); returned slices are safe for callers to mutate.
func TestScopesForRole(t *testing.T) {
	admin := ScopesForRole(RoleAdmin)
	member := ScopesForRole(RoleMember)
	viewer := ScopesForRole(RoleViewer)

	// Admin must cover every scope: AllScopes is defined as the admin set,
	// so the interesting assertion is that member and viewer are subsets.
	adminSet := make(map[string]bool, len(admin))
	for _, s := range admin {
		adminSet[s] = true
	}
	for _, s := range member {
		if !adminSet[s] {
			t.Errorf("member scope %q missing from admin set", s)
		}
	}
	for _, s := range viewer {
		if !adminSet[s] {
			t.Errorf("viewer scope %q missing from admin set", s)
		}
	}
	// Viewer must not hold any write scope.
	for _, s := range viewer {
		if strings.HasSuffix(s, ":write") {
			t.Errorf("viewer role grants write scope %q", s)
		}
	}
	if got := ScopesForRole("no-such-role"); got != nil {
		t.Errorf("ScopesForRole(unknown) = %v, want nil (default deny)", got)
	}
	// Member is the full interactive user: the settings page's read
	// surfaces (settings:read carries no secrets — the API exposes only
	// *_set booleans) and plugin management are part of normal usage,
	// while rewriting server settings stays administrative.
	memberSet := make(map[string]bool, len(member))
	for _, s := range member {
		memberSet[s] = true
	}
	for _, s := range []string{ScopeSettingsRead, ScopePluginsRead, ScopePluginsWrite} {
		if !memberSet[s] {
			t.Errorf("member role lacks interactive surface scope %q", s)
		}
	}
	if memberSet[ScopeSettingsWrite] {
		t.Error("member role grants settings:write (server-settings rewrite must stay admin-only)")
	}
	// Returned slices must be safe to mutate by callers.
	member[0] = "mutated"
	if reflect.DeepEqual(ScopesForRole(RoleMember), member) {
		t.Error("ScopesForRole returns shared backing array across calls")
	}
}

// Given AllScopes, When a caller mutates the returned slice, Then a fresh
// AllScopes call is unaffected (no shared backing array).
func TestAllScopesClone(t *testing.T) {
	all := AllScopes()
	all[0] = "mutated"
	if AllScopes()[0] == "mutated" {
		t.Error("AllScopes() returns shared backing array")
	}
}
