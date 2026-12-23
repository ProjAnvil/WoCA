package webfx

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// Given routes registered per method with a path parameter, When requests
// arrive, Then the matching method+pattern serves the handler (param
// extracted), an unknown path is 404, and a known path with the wrong
// method is 405.
func TestRouterMethodRouting(t *testing.T) {
	r := New(Options{})
	r.GET("/api/things/{id}", func(c *Ctx) { c.JSON(200, map[string]string{"id": c.Param("id")}) })
	r.POST("/api/things", func(c *Ctx) { c.Status(201) })

	for _, tc := range []struct {
		method, path, wantBody string
		wantStatus             int
	}{
		{"GET", "/api/things/abc", `{"id":"abc"}`, 200},
		{"POST", "/api/things", "", 201},
		{"GET", "/api/nope", "404 page not found\n", 404},
		{"PUT", "/api/things", "Method Not Allowed\n", 405},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		r.Handler().ServeHTTP(rec, req)
		if rec.Code != tc.wantStatus {
			t.Errorf("%s %s: status = %d, want %d", tc.method, tc.path, rec.Code, tc.wantStatus)
		}
		if tc.wantBody != "" && !strings.Contains(rec.Body.String(), tc.wantBody) {
			t.Errorf("%s %s: body = %q, want to contain %q", tc.method, tc.path, rec.Body.String(), tc.wantBody)
		}
	}
}

// Given both a literal route and a wildcard route matching the same path,
// When the request arrives, Then the literal handler wins.
func TestRouterPrecedenceLiteralOverWildcard(t *testing.T) {
	r := New(Options{})
	r.GET("/api/things/edit", func(c *Ctx) { c.Status(200) })
	r.GET("/api/things/{id}", func(c *Ctx) { c.Status(299) })
	req := httptest.NewRequest("GET", "/api/things/edit", nil)
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("literal must win over wildcard: status = %d", rec.Code)
	}
}

// Given the same method+pattern registered twice, When the second
// registration happens, Then it panics at startup (registration time),
// not at request time.
func TestRouterDuplicatePatternPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("duplicate pattern must panic at registration (startup error)")
		}
	}()
	r := New(Options{})
	r.GET("/api/x", func(c *Ctx) {})
	r.GET("/api/x", func(c *Ctx) {})
}

// Given global middleware and a group carrying its own two middlewares,
// When a group route is served, Then they run in order global, groupA,
// groupB; when a route outside the group is served, Then only the global
// middleware runs (no leak).
func TestGroupScopesMiddleware(t *testing.T) {
	r := New(Options{})
	var order []string
	mk := func(name string) Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				order = append(order, name)
				next.ServeHTTP(w, req)
			})
		}
	}
	r.Use(mk("global"))
	g := r.Group("/api/v1", mk("groupA"), mk("groupB"))
	g.GET("/things", func(c *Ctx) { c.Status(200) })
	r.GET("/outside", func(c *Ctx) { c.Status(200) })

	req := httptest.NewRequest("GET", "/api/v1/things", nil)
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, req)
	if got := strings.Join(order, ","); got != "global,groupA,groupB" {
		t.Fatalf("group middleware order = %q, want global,groupA,groupB", got)
	}

	order = nil
	req = httptest.NewRequest("GET", "/outside", nil)
	r.Handler().ServeHTTP(httptest.NewRecorder(), req)
	if got := strings.Join(order, ","); got != "global" {
		t.Fatalf("group middleware leaked outside the group: %q", got)
	}
}

// Given Chain over two middlewares, When a request passes through, Then
// they run in registration order, outermost first (a, then b).
func TestChainOrderOutermostFirst(t *testing.T) {
	var order []string
	mk := func(name string) Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				order = append(order, name)
				next.ServeHTTP(w, r)
			})
		}
	}
	h := Chain(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}), mk("a"), mk("b"))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if got := strings.Join(order, ","); got != "a,b" {
		t.Fatalf("chain order = %q, want a,b (registration order, outermost first)", got)
	}
}

// Given handlers replying via c.JSON and c.Error, When responses are
// served, Then JSON carries an explicit utf-8 content type and parses, and
// errors render the {"error":...} envelope with the given status.
func TestCtxJSONAndErrorEnvelopes(t *testing.T) {
	r := New(Options{})
	r.GET("/ok", func(c *Ctx) { c.JSON(200, map[string]int{"n": 1}) })
	r.GET("/err", func(c *Ctx) { c.Error(409, "boom") })
	h := r.Handler()

	req := httptest.NewRequest("GET", "/ok", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "charset=utf-8") {
		t.Errorf("JSON content type = %q, want explicit utf-8", ct)
	}
	var v map[string]int
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || v["n"] != 1 {
		t.Errorf("JSON body = %q err=%v", rec.Body.String(), err)
	}

	req = httptest.NewRequest("GET", "/err", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), `"error":"boom"`) {
		t.Errorf("error envelope = %d %q", rec.Code, rec.Body.String())
	}
}

// Given a handler binding the request body, When the body exceeds
// MaxBodyBytes, Then Bind fails with 400; a normal-sized JSON body binds
// fine.
func TestCtxBindCapsBody(t *testing.T) {
	r := New(Options{})
	r.POST("/bind", func(c *Ctx) {
		var v map[string]string
		if err := c.Bind(&v); err != nil {
			c.Error(400, err.Error())
			return
		}
		c.JSON(200, v)
	})
	h := r.Handler()

	body := bytes.Repeat([]byte("a"), MaxBodyBytes+1)
	req := httptest.NewRequest("POST", "/bind", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("oversized body: status = %d, want 400", rec.Code)
	}

	req = httptest.NewRequest("POST", "/bind", strings.NewReader(`{"k":"v"}`))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"k":"v"`) {
		t.Fatalf("normal bind: %d %q", rec.Code, rec.Body.String())
	}
}

// Given a handler using Set/Get, Query, and Stream, When the request is
// served, Then context values round-trip, the query parameter is read,
// and the streamed body and content type reach the response verbatim.
func TestCtxValuesQueryStream(t *testing.T) {
	r := New(Options{})
	r.GET("/s", func(c *Ctx) {
		c.Set("marker", "on")
		if v, ok := c.Get("marker"); !ok || v != "on" {
			t.Error("Set/Get round-trip failed")
		}
		if c.Query("q") != "1" {
			t.Errorf("Query = %q, want 1", c.Query("q"))
		}
		_ = c.Stream(200, "text/event-stream", strings.NewReader("data: x\n\n"))
	})
	req := httptest.NewRequest("GET", "/s?q=1", nil)
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Body.String() != "data: x\n\n" {
		t.Fatalf("stream body = %d %q", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("stream content type = %q", ct)
	}
}

// Given a stdlib handler mounted directly and another wrapped via
// FromHTTP, When both routes are served, Then each responds with the
// stdlib behavior intact (status 204, raw body).
func TestAdaptersRoundTrip(t *testing.T) {
	r := New(Options{})
	// An existing stdlib handler mounts directly.
	r.Handle("GET /plain", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(204)
	}))
	// A Ctx handler wraps an existing handler via FromHTTP.
	r.GET("/mixed", FromHTTP(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("from-stdlib"))
	})))
	h := r.Handler()

	req := httptest.NewRequest("GET", "/plain", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 204 {
		t.Fatalf("plain handler: %d", rec.Code)
	}

	req = httptest.NewRequest("GET", "/mixed", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Body.String() != "from-stdlib" {
		t.Fatalf("mixed adapter body = %q", rec.Body.String())
	}
}

// Given Use called with nil, When a route is served, Then the chain is
// unbroken and the handler answers normally.
func TestUseNilMiddlewareIsNoop(t *testing.T) {
	r := New(Options{})
	r.Use(nil)
	r.GET("/x", func(c *Ctx) { c.Status(200) })
	req := httptest.NewRequest("GET", "/x", nil)
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("nil middleware broke the chain: %d", rec.Code)
	}
}

// Given Options.Wrap and a Use'd middleware, When a request passes
// through, Then the Wrap sits outermost (runs before the chain).
func TestOptionsWrapSitsOutermost(t *testing.T) {
	var order []string
	r := New(Options{Wrap: func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			order = append(order, "outer")
			next.ServeHTTP(w, req)
		})
	}})
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			order = append(order, "chain")
			next.ServeHTTP(w, req)
		})
	})
	r.GET("/x", func(c *Ctx) { c.Status(200) })
	r.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/x", nil))
	if got := strings.Join(order, ","); got != "outer,chain" {
		t.Fatalf("order = %q, want outer,chain", got)
	}
}

// Given the framework's own source files (the webfx companion of the
// gateway vocabulary test — import-direction checks cannot see route
// names and cookie strings baked into infrastructure), When each file is
// scanned for edition surface vocabulary, Then no banned token appears;
// tests are excluded because fixtures may use realistic paths.
func TestStaysVocabularyFree(t *testing.T) {
	banned := []string{
		"/api/auth/login", // bridge login (declared by cmd/woca-bridge)
		"/api/native",     // native-client surface (cmd/woca-scheduler)
		"woca_session",    // bridge session cookie (ee/bridge owns it)
		"/gw/",            // machine channel (ee/entrygw owns it)
		"/tunnel/",        // bridge tunnels (ee/edgegw owns it)
	}
	for _, name := range []string{"webfx.go", "ctx.go", "middleware.go", "lifecycle.go", "spa.go"} {
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, token := range banned {
			if strings.Contains(string(src), token) {
				t.Errorf("webfx/%s knows edition vocabulary: %q", name, token)
			}
		}
	}
}
