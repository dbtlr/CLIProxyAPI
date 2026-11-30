package gemini

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/accessprofile"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	sdkconfig "github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

func geminiDetail(t *testing.T, handler *GeminiAPIHandler, action string, metadata map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	engine := gin.New()
	engine.GET("/v1beta/models/*action", func(c *gin.Context) {
		c.Set("userApiKey", "k-gemini")
		c.Set("accessProvider", "config-inline")
		if metadata != nil {
			c.Set("accessMetadata", metadata)
		}
		handler.GeminiGetHandler(c)
	})
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1beta/models/"+action, nil))
	return recorder
}

func TestGeminiGetHandlerHidesModelsOutsideTheProfile(t *testing.T) {
	const clientID = "gemini-access-profile-detail-test"
	registryRef := registry.GetGlobalRegistry()
	registryRef.RegisterClient(clientID, "gemini", []*registry.ModelInfo{
		{ID: "ap-gemini-allowed", Name: "models/ap-gemini-allowed"},
		{ID: "ap-gemini-hidden", Name: "models/ap-gemini-hidden"},
	})
	t.Cleanup(func() { registryRef.UnregisterClient(clientID) })

	cfg := &sdkconfig.SDKConfig{
		APIKeys: []string{"k-gemini"},
		AccessProfiles: map[string]config.AccessProfile{
			"gemini": {APIKeys: []string{"k-gemini"}, Models: []string{"AP-GEMINI-ALLOWED"}},
		},
	}
	handler := NewGeminiAPIHandler(handlers.NewBaseAPIHandlers(cfg, nil))

	missing := geminiDetail(t, handler, "ap-gemini-does-not-exist", nil)
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing model: %d", missing.Code)
	}
	for _, metadata := range []map[string]string{nil, {accessprofile.MetadataKey: `["ap-gemini-allowed"]`}} {
		hidden := geminiDetail(t, handler, "ap-gemini-hidden", metadata)
		if hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
			t.Errorf("hidden model must be answered as missing: %d %s", hidden.Code, hidden.Body.String())
		}
		allowed := geminiDetail(t, handler, "models/ap-gemini-allowed", metadata)
		if allowed.Code != http.StatusOK || ojson.GetBytes(allowed.Body.Bytes(), "name").String() != "models/ap-gemini-allowed" {
			t.Errorf("allowed model: %d %s", allowed.Code, allowed.Body.String())
		}
	}

	unrestricted := NewGeminiAPIHandler(handlers.NewBaseAPIHandlers(&sdkconfig.SDKConfig{APIKeys: []string{"k-gemini"}}, nil))
	if rr := geminiDetail(t, unrestricted, "ap-gemini-hidden", nil); rr.Code != http.StatusOK {
		t.Errorf("without profiles every model is visible: %d", rr.Code)
	}
}
