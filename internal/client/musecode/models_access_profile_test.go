package musecode

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/accessprofile"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

func museCodeModelsFor(t *testing.T, cfg *config.Config, metadata map[string]string) []byte {
	t.Helper()
	gin.SetMode(gin.TestMode)
	handler := NewHandler(nil, cfg)
	router := gin.New()
	router.GET("/muse-code/models", func(c *gin.Context) {
		c.Set("userApiKey", "k-muse")
		c.Set("accessProvider", "config-inline")
		if metadata != nil {
			c.Set("accessMetadata", metadata)
		}
		handler.HandleModels(c)
	})
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/muse-code/models", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", recorder.Code, recorder.Body.String())
	}
	return recorder.Body.Bytes()
}

func TestHandleModelsWithoutWriterAppliesTheProfile(t *testing.T) {
	const clientID = "musecode-access-profile-models"
	registry.GetGlobalRegistry().RegisterClient(clientID, "openai", []*registry.ModelInfo{
		{ID: "ap-muse-allowed", Object: "model"},
		{ID: "ap-muse-hidden", Object: "model"},
	})
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(clientID) })

	restricted := &config.Config{SDKConfig: config.SDKConfig{
		APIKeys: []string{"k-muse"},
		AccessProfiles: map[string]config.AccessProfile{
			"muse": {APIKeys: []string{"k-muse"}, Models: []string{"ap-muse-allowed"}},
		},
	}}
	for _, metadata := range []map[string]string{nil, {accessprofile.MetadataKey: `["ap-muse-allowed"]`}} {
		_, byID := parseModelsByID(t, museCodeModelsFor(t, restricted, metadata))
		if _, ok := byID["ap-muse-allowed"]; !ok {
			t.Errorf("allowed model is missing: %v", byID)
		}
		if _, ok := byID["ap-muse-hidden"]; ok {
			t.Errorf("hidden model is listed")
		}
	}

	plain := &config.Config{SDKConfig: config.SDKConfig{APIKeys: []string{"k-muse"}}}
	_, byID := parseModelsByID(t, museCodeModelsFor(t, plain, nil))
	if _, ok := byID["ap-muse-hidden"]; !ok {
		t.Errorf("without profiles every model is listed")
	}
}
