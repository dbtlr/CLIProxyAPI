package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/accessprofile"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	sdkconfig "github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// accessProfileCatalogHost replaces the model list body, the way a plugin can.
type accessProfileCatalogHost struct {
	issue7499InterceptorHost
	body string
}

func (h *accessProfileCatalogHost) InterceptResponse(context.Context, pluginapi.ResponseInterceptRequest) pluginapi.ResponseInterceptResponse {
	return pluginapi.ResponseInterceptResponse{Body: []byte(h.body)}
}

func accessProfileSnapshot() *sdkconfig.SDKConfig {
	return &sdkconfig.SDKConfig{
		APIKeys: []string{"k-codex"},
		AccessProfiles: map[string]config.AccessProfile{
			"codex": {APIKeys: []string{"k-codex"}, Models: []string{"gpt-*"}},
		},
	}
}

// writeModelList runs WriteModelListResponse for a caller the built-in key check
// authenticated with metadata.
func writeModelList(handler *BaseAPIHandler, metadata map[string]string, detailID string, body []byte) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	rr := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rr)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	c.Set("userApiKey", "k-codex")
	c.Set("accessProvider", "config-inline")
	if metadata != nil {
		c.Set("accessMetadata", metadata)
	}
	if detailID != "" {
		c.Set(ModelDetailIDContextKey, detailID)
	}
	handler.WriteModelListResponse(c, "openai", body)
	return rr
}

func TestWriteModelListFiltersAfterPluginInterceptor(t *testing.T) {
	handler := NewBaseAPIHandlers(accessProfileSnapshot(), nil)
	handler.SetPluginHost(&accessProfileCatalogHost{body: `{"object":"list","data":[{"id":"gpt-5"},{"id":"plugin-hidden"}]}`})
	metadata := map[string]string{accessprofile.MetadataKey: `["gpt-*"]`}

	rr := writeModelList(handler, metadata, "", []byte(`{"object":"list","data":[{"id":"gpt-5"}]}`))
	if rr.Code != http.StatusOK || rr.Body.String() != `{"object":"list","data":[{"id":"gpt-5"}]}` {
		t.Fatalf("list: %d %s", rr.Code, rr.Body.String())
	}
	if rr := writeModelList(handler, metadata, "plugin-hidden", []byte(`{"data":[]}`)); rr.Code != http.StatusNotFound {
		t.Fatalf("detail of a model the plugin added: %d %s", rr.Code, rr.Body.String())
	}
	if rr := writeModelList(handler, metadata, "gpt-5", []byte(`{"data":[]}`)); rr.Code != http.StatusOK || ojson.GetBytes(rr.Body.Bytes(), "id").String() != "gpt-5" {
		t.Fatalf("detail of an allowed model: %d %s", rr.Code, rr.Body.String())
	}
}

func TestWriteModelListAnswersErrorForCatalogItCannotFilter(t *testing.T) {
	handler := NewBaseAPIHandlers(accessProfileSnapshot(), nil)
	handler.SetPluginHost(&accessProfileCatalogHost{body: `{"object":"list","Data":[{"id":"plugin-hidden"}]}`})
	rr := writeModelList(handler, nil, "", []byte(`{"data":[]}`))
	if rr.Code != http.StatusBadGateway {
		t.Fatalf("status = %d body = %s", rr.Code, rr.Body.String())
	}
	if ojson.GetBytes(rr.Body.Bytes(), "error.message").String() != "Invalid model catalog" {
		t.Errorf("body = %s", rr.Body.String())
	}
}

func TestWriteModelListIsByteIdenticalWithoutProfiles(t *testing.T) {
	body := []byte("{ \"data\" : [ {\"id\":\"b\"}, {\"id\":\"a\" ,\"x\":1} ],\"Data\":7 }")
	for label, cfg := range map[string]*sdkconfig.SDKConfig{
		"no profiles":         {APIKeys: []string{"k-codex"}},
		"unrestricted caller": {APIKeys: []string{"k-codex"}, AccessProfiles: map[string]config.AccessProfile{"all": {APIKeys: []string{"k-codex"}, Models: []string{"*"}}}},
	} {
		handler := NewBaseAPIHandlers(cfg, nil)
		rr := writeModelList(handler, nil, "", body)
		if rr.Code != http.StatusOK || rr.Body.String() != string(body) {
			t.Errorf("%s: %d %q", label, rr.Code, rr.Body.String())
		}
	}
}
