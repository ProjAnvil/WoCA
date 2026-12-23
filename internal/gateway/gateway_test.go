package gateway

import (
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/projanvil/woca/engine/platform/tenancy"
	"github.com/projanvil/woca/internal/platform/authn"
	"github.com/projanvil/woca/internal/platform/authz"
)

// okHandler records that the request reached the handler and carries a
// tenancy context.
type okHandler struct {
	reached bool
	tc      tenancy.Context
	ok      bool
}

func (h *okHandler) ServeHTTP(_ http.ResponseWriter, r *http.Request) {
	h.reached = true
	h.tc, h.ok = tenancy.FromContext(r.Context())
}

// Given each authn provider and request shape in the table, When the
// Authenticate middleware serves the request, Then local provider passes
// API routes injecting the local tenant context, static provider accepts a
// (case-insensitive) Bearer token injecting its context and rejects bad
// tokens and non-Bearer schemes with 401, and exempt paths (health, SPA)
// pass through without a tenancy context.
func TestAuthenticate(t *testing.T) {
	tenantCtx := tenancy.Context{TenantID: "t1", UserID: "u1", Scopes: []string{authz.ScopeRunsRead}}

	tests := []struct {
		name       string
		provider   authn.Provider
		header     string
		path       string
		wantStatus int // 0 means the request reaches the handler
		wantTC     tenancy.Context
	}{
		{
			name:     "local provider passes api route without header",
			provider: authn.NewLocal(),
			path:     "/api/runs",
			wantTC:   tenancy.Local(),
		},
		{
			name:     "static provider with bearer token",
			provider: authn.NewStatic("tok", tenantCtx),
			header:   "Bearer tok",
			path:     "/api/sessions",
			wantTC:   tenantCtx,
		},
		{
			name:     "bearer scheme is case-insensitive",
			provider: authn.NewStatic("tok", tenantCtx),
			header:   "bearer tok",
			path:     "/api/sessions",
			wantTC:   tenantCtx,
		},
		{
			name:       "static provider rejects bad token",
			provider:   authn.NewStatic("tok", tenantCtx),
			header:     "Bearer wrong",
			path:       "/api/sessions",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "non-bearer scheme rejected",
			provider:   authn.NewLocal(),
			header:     "Basic dXNlcjpwYXNz",
			path:       "/api/sessions",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:     "health path exempt",
			provider: authn.NewStatic("tok", tenantCtx),
			path:     "/api/health",
			wantTC:   tenancy.Context{}, // no context injected
		},
		{
			name:     "spa path passes through without context",
			provider: authn.NewStatic("tok", tenantCtx),
			path:     "/assets/app.js",
			wantTC:   tenancy.Context{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &okHandler{}
			srv := httptest.NewServer(Authenticate(tt.provider, nil, nil)(h))
			defer srv.Close()

			req, err := http.NewRequest(http.MethodGet, srv.URL+tt.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tt.header != "" {
				req.Header.Set("Authorization", tt.header)
			}
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()

			if tt.wantStatus != 0 {
				if resp.StatusCode != tt.wantStatus {
					t.Fatalf("status = %d, want %d", resp.StatusCode, tt.wantStatus)
				}
				if h.reached {
					t.Error("request reached handler despite rejection")
				}
				return
			}
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200", resp.StatusCode)
			}
			if !h.reached {
				t.Fatal("request did not reach handler")
			}
			if !reflect.DeepEqual(h.tc, tt.wantTC) {
				t.Errorf("tenancy context = %+v, want %+v", h.tc, tt.wantTC)
			}
		})
	}
}

// Given a static provider and a wrong Bearer token, When authentication
// rejects the API request, Then the response carries a "Bearer"
// WWW-Authenticate header.
func TestAuthenticateWWWAuthenticateHeader(t *testing.T) {
	srv := httptest.NewServer(Authenticate(authn.NewStatic("tok", tenancy.Context{TenantID: "t"}), nil, nil)(http.NotFoundHandler()))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/runs", nil)
	req.Header.Set("Authorization", "Bearer wrong")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := resp.Header.Get("WWW-Authenticate"); got != "Bearer" {
		t.Errorf("WWW-Authenticate = %q, want %q", got, "Bearer")
	}
}

// Given the tenancy contexts in the table, When RequireScope guards a
// handler, Then a granted scope passes, a missing scope is denied with 403
// before the handler, and a request with no tenancy context at all (the
// middleware-order bug) is also denied.
func TestRequireScope(t *testing.T) {
	tests := []struct {
		name       string
		tc         *tenancy.Context
		scope      string
		wantStatus int
	}{
		{
			name:  "granted scope passes",
			tc:    &tenancy.Context{TenantID: "t", Scopes: []string{authz.ScopeRunsWrite}},
			scope: authz.ScopeRunsWrite,
		},
		{
			name:       "missing scope denied",
			tc:         &tenancy.Context{TenantID: "t", Scopes: []string{authz.ScopeRunsRead}},
			scope:      authz.ScopeRunsWrite,
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "no tenancy context denied (middleware order bug)",
			tc:         nil,
			scope:      authz.ScopeRunsRead,
			wantStatus: http.StatusForbidden,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &okHandler{}
			var handler http.Handler = h
			handler = RequireScope(authz.NewLocal(), tt.scope)(handler)

			r := httptest.NewRequest(http.MethodPost, "/api/runs", nil)
			if tt.tc != nil {
				r = r.WithContext(tenancy.NewContext(r.Context(), *tt.tc))
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)

			if tt.wantStatus != 0 {
				if w.Code != tt.wantStatus {
					t.Fatalf("status = %d, want %d", w.Code, tt.wantStatus)
				}
				if h.reached {
					t.Error("request reached handler despite denial")
				}
				return
			}
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", w.Code)
			}
		})
	}
}

// Given the full middleware chain (scope check then authentication) with
// the local provider, When a settings write passes through in personal
// mode, Then every layer allows it and the handler sees the local tenancy
// context — the regression guard for "same code path, relaxed policy".
func TestChainLocalProvider(t *testing.T) {
	h := &okHandler{}
	handler := http.Handler(h)
	handler = RequireScope(authz.NewLocal(), authz.ScopeSettingsWrite)(handler)
	handler = Authenticate(authn.NewLocal(), nil, nil)(handler)

	r := httptest.NewRequest(http.MethodPut, "/api/settings", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (local mode must not block)", w.Code)
	}
	if !h.ok {
		t.Fatal("tenancy context missing after local authentication")
	}
	if !reflect.DeepEqual(h.tc, tenancy.Local()) {
		t.Errorf("tenancy context = %+v, want local", h.tc)
	}
}

// Given the RequireLocalTenant middleware, When requests arrive, Then
// non-API paths and /api/health pass regardless of tenancy; API paths are
// 403 without a tenancy context or with a foreign tenant and 200 with the
// local tenant; a declared exempt prefix (session-lifecycle surface)
// passes for foreign tenants only when the deployment form declares it,
// and stays gated when undeclared.
func TestRequireLocalTenantGatesAPI(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	h := RequireLocalTenant()(next)

	// Non-API paths pass regardless of tenancy.
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("static path = %d", w.Code)
	}

	// API paths need the local tenant injected.
	r = httptest.NewRequest(http.MethodGet, "/api/models", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("missing tenancy = %d", w.Code)
	}
	r = r.WithContext(tenancy.NewContext(r.Context(), tenancy.Local()))
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("local tenant = %d", w.Code)
	}
	r2 := httptest.NewRequest(http.MethodGet, "/api/models", nil)
	r2 = r2.WithContext(tenancy.NewContext(r2.Context(), tenancy.Context{TenantID: "tX"}))
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r2)
	if w.Code != http.StatusForbidden {
		t.Fatalf("foreign tenant = %d", w.Code)
	}
	// Session-lifecycle surfaces are exempt only when the deployment
	// form declares the prefix — core no longer hardcodes any.
	hDeclared := RequireLocalTenant("/api/native/")(next)
	r3 := httptest.NewRequest(http.MethodGet, "/api/native/session", nil)
	r3 = r3.WithContext(tenancy.NewContext(r3.Context(), tenancy.Context{TenantID: "tX"}))
	w = httptest.NewRecorder()
	hDeclared.ServeHTTP(w, r3)
	// ... and stay gated when it does not.
	r3b := httptest.NewRequest(http.MethodGet, "/api/native/session", nil)
	r3b = r3b.WithContext(tenancy.NewContext(r3b.Context(), tenancy.Context{TenantID: "tX"}))
	w3b := httptest.NewRecorder()
	h.ServeHTTP(w3b, r3b)
	if w3b.Code != http.StatusForbidden {
		t.Fatalf("undeclared native prefix = %d, want 403", w3b.Code)
	}
	if w.Code != http.StatusOK {
		t.Fatalf("native surface for foreign tenant = %d", w.Code)
	}
	// So is the health probe.
	r4 := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r4)
	if w.Code != http.StatusOK {
		t.Fatalf("health = %d", w.Code)
	}
}

// Given the middleware package's own source (import-direction checks
// cannot see route names and cookie strings baked into core), When the
// file is scanned for edition surface vocabulary, Then no banned token
// appears — bootstrap exchanges and cookie names belong to the deployment
// forms that own them.
func TestCoreStaysVocabularyFree(t *testing.T) {
	src, err := os.ReadFile("gateway.go")
	if err != nil {
		t.Fatal(err)
	}
	banned := []string{
		"/api/auth/login", // bridge login (declared by cmd/woca-bridge)
		"/api/native",     // native-client surface (cmd/woca-scheduler)
		"woca_session",    // bridge session cookie (ee/bridge owns it)
		"activatePath",    // removed constant names
		"loginPath",
		"nativePrefix",
		"SessionCookie",
	}
	for _, token := range banned {
		if strings.Contains(string(src), token) {
			t.Errorf("core middleware knows edition vocabulary: %q", token)
		}
	}
}
