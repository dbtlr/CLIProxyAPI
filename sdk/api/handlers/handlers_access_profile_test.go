package handlers

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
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
	body    string
	headers http.Header
}

func (h *accessProfileCatalogHost) InterceptResponse(context.Context, pluginapi.ResponseInterceptRequest) pluginapi.ResponseInterceptResponse {
	return pluginapi.ResponseInterceptResponse{Body: []byte(h.body), Headers: h.headers}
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
	var completions []pluginapi.RequestCompletion
	handler.SetPluginHost(&handlerInterceptorTestHost{
		interceptResponse: func(context.Context, pluginapi.ResponseInterceptRequest) pluginapi.ResponseInterceptResponse {
			return pluginapi.ResponseInterceptResponse{Body: []byte(`{"object":"list","Data":[{"id":"plugin-hidden"}]}`)}
		},
		completeRequest: func(_ context.Context, completion pluginapi.RequestCompletion) {
			completions = append(completions, completion)
		},
	})
	rr := writeModelList(handler, nil, "", []byte(`{"data":[]}`))
	if rr.Code != http.StatusBadGateway {
		t.Fatalf("status = %d body = %s", rr.Code, rr.Body.String())
	}
	if ojson.GetBytes(rr.Body.Bytes(), "error.message").String() != "Invalid model catalog" {
		t.Errorf("body = %s", rr.Body.String())
	}
	if len(completions) != 1 || completions[0].Outcome != pluginapi.RequestCompletionFailed || completions[0].StatusCode != http.StatusBadGateway || completions[0].Error == "" {
		t.Errorf("plugin completions = %+v, want one failed 502", completions)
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

func TestWriteModelListRemovesEntryWithDuplicateReferenceFromPlugin(t *testing.T) {
	metadata := map[string]string{accessprofile.MetadataKey: `["gpt-*"]`}
	for _, body := range []string{
		`{"models":[{"slug":"gpt-5","upgrade":null,"upgrade":"secret-hidden-model"}]}`,
		`{"data":[{"id":"gpt-5","metadata":{"muse-code":{"background_agent_model":null,"background_agent_model":"secret-hidden-model"}}}]}`,
	} {
		handler := NewBaseAPIHandlers(accessProfileSnapshot(), nil)
		handler.SetPluginHost(&accessProfileCatalogHost{body: body})
		rr := writeModelList(handler, metadata, "", []byte(`{"data":[]}`))
		if strings.Contains(rr.Body.String(), "secret-hidden-model") {
			t.Errorf("leak: %d %s", rr.Code, rr.Body.String())
		}
	}
}

func TestWriteModelListDropsPluginContentLengthWhenFiltered(t *testing.T) {
	pluginBody := `{"object":"list","data":[{"id":"gpt-5"},{"id":"plugin-hidden-model-with-a-long-name"}]}`
	handler := NewBaseAPIHandlers(accessProfileSnapshot(), nil)
	handler.SetPluginHost(&accessProfileCatalogHost{
		body:    pluginBody,
		headers: http.Header{"Content-Length": []string{strconv.Itoa(len(pluginBody))}},
	})
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/v1/models", func(c *gin.Context) {
		c.Set("userApiKey", "k-codex")
		c.Set("accessProvider", "config-inline")
		c.Set("accessMetadata", map[string]string{accessprofile.MetadataKey: `["gpt-*"]`})
		handler.WriteModelListResponse(c, "openai", []byte(`{"data":[]}`))
	})
	server := httptest.NewServer(engine)
	defer server.Close()

	resp, errGet := http.Get(server.URL + "/v1/models")
	if errGet != nil {
		t.Fatalf("get: %v", errGet)
	}
	defer func() {
		if errClose := resp.Body.Close(); errClose != nil {
			t.Errorf("close: %v", errClose)
		}
	}()
	got, errRead := io.ReadAll(resp.Body)
	if errRead != nil {
		t.Fatalf("read body: %v (read %q)", errRead, got)
	}
	if string(got) != `{"object":"list","data":[{"id":"gpt-5"}]}` {
		t.Errorf("body = %s", got)
	}
}

// A plugin's Content-Length is left alone when the profile removes nothing.
func TestWriteModelListKeepsPluginContentLengthWhenUnchanged(t *testing.T) {
	pluginBody := `{"object":"list","data":[{"id":"gpt-5"}]}`
	handler := NewBaseAPIHandlers(accessProfileSnapshot(), nil)
	handler.SetPluginHost(&accessProfileCatalogHost{
		body:    pluginBody,
		headers: http.Header{"Content-Length": []string{strconv.Itoa(len(pluginBody))}},
	})
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	c.Set("userApiKey", "k-codex")
	c.Set("accessProvider", "config-inline")
	c.Set("accessMetadata", map[string]string{accessprofile.MetadataKey: `["gpt-*"]`})
	handler.WriteModelListResponse(c, "openai", []byte(`{"data":[]}`))

	if got := recorder.Header().Get("Content-Length"); got != strconv.Itoa(len(pluginBody)) {
		t.Errorf("Content-Length = %q, want %d", got, len(pluginBody))
	}
	if recorder.Body.String() != pluginBody {
		t.Errorf("body = %s", recorder.Body.String())
	}
}
