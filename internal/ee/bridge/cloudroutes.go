// cloudroutes.go mounts the cloud-access channel's HTTP management
// surface (GET/PUT/reset of the edge channel) behind the admin scope
// gate. The channel engine itself lives in cloudaccess.go.

package bridge

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/projanvil/woca/internal/platform/authz"
	"github.com/projanvil/woca/internal/platform/httpx"
)

// CloudAccessRoutes mounts the settings-page API. Cloud access is the
// owner's governance surface: with members holding settings:read for the
// interactive surfaces, the whole section — reads included — sits behind
// settings:write, the admin authority.
func CloudAccessRoutes(mux *http.ServeMux, ca *CloudAccess, admin func(scope string) func(http.HandlerFunc) http.Handler) {
	mux.Handle("GET /api/cloud-access", admin(authz.ScopeSettingsWrite)(ca.handleGet))
	mux.Handle("PUT /api/cloud-access", admin(authz.ScopeSettingsWrite)(ca.handlePut))
	mux.Handle("POST /api/cloud-access/reset", admin(authz.ScopeSettingsWrite)(ca.handleReset))
}

func (c *CloudAccess) handleGet(w http.ResponseWriter, _ *http.Request) {
	writeJSONBridge(w, http.StatusOK, c.Snapshot())
}

func (c *CloudAccess) handlePut(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL             string `json:"url"`
		EnrollmentToken string `json:"enrollment_token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSONBridge(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	if req.URL != "" && !strings.HasPrefix(req.URL, "http://") && !strings.HasPrefix(req.URL, "https://") {
		writeJSONBridge(w, http.StatusBadRequest, map[string]string{"error": "url must start with http:// or https://"})
		return
	}
	if err := c.Configure(req.URL, req.EnrollmentToken); err != nil {
		if errors.Is(err, ErrEnvPinsURL) {
			writeJSONBridge(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		writeJSONBridge(w, http.StatusInternalServerError, map[string]string{"error": "unavailable"})
		return
	}
	writeJSONBridge(w, http.StatusOK, c.Snapshot())
}

func (c *CloudAccess) handleReset(w http.ResponseWriter, _ *http.Request) {
	if err := c.Reset(); err != nil {
		writeJSONBridge(w, http.StatusInternalServerError, map[string]string{"error": "unavailable"})
		return
	}
	writeJSONBridge(w, http.StatusOK, c.Snapshot())
}

func writeJSONBridge(w http.ResponseWriter, code int, v any) {
	httpx.WriteJSON(w, code, v)
}
