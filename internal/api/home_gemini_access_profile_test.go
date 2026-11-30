package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/home"
)

// A Home-mode Gemini model detail outside the caller's access profile is answered
// exactly as a model that does not exist.
func TestHomeGeminiModelDetailHonorsAccessProfile(t *testing.T) {
	server := newTestServer(t)
	server.cfg.Home.Enabled = true
	server.cfg.AccessProfiles = map[string]config.AccessProfile{
		"default": {Models: []string{"other-*"}},
	}
	engine := gin.New()
	engine.GET("/v1beta/models/*action", server.geminiGetHandler(nil))

	client := newHomeCatalogClient(t, `{"gemini": [{"id": "gemini-3.8-flash"}]}`)
	previousHome := home.Current()
	home.SetCurrent(client)
	t.Cleanup(func() { home.SetCurrent(previousHome) })

	get := func(model string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1beta/models/"+model, nil))
		return recorder
	}

	hidden := get("gemini-3.8-flash")
	missing := get("no-such-model")
	if hidden.Code != http.StatusNotFound {
		t.Fatalf("hidden model status = %d, want 404; body=%s", hidden.Code, hidden.Body.String())
	}
	if hidden.Body.String() != missing.Body.String() {
		t.Fatalf("hidden model body = %s, want the missing model body %s", hidden.Body.String(), missing.Body.String())
	}

	server.cfg.AccessProfiles = map[string]config.AccessProfile{
		"default": {Models: []string{"gemini-*"}},
	}
	if allowed := get("gemini-3.8-flash"); allowed.Code != http.StatusOK {
		t.Fatalf("allowed model status = %d, want 200; body=%s", allowed.Code, allowed.Body.String())
	}
}
