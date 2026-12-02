package openai

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/accessprofile"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	sdkaccess "github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	sdkconfig "github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

const (
	profileGPTModel    = "ap-handler-gpt-model"
	profileClaudeModel = "ap-handler-claude-model"
)

func profileHandlerConfig() *sdkconfig.SDKConfig {
	return &sdkconfig.SDKConfig{
		APIKeys: []string{"k-gpt", "k-claude"},
		AccessProfiles: map[string]config.AccessProfile{
			"gpt":    {APIKeys: []string{"k-gpt"}, Models: []string{"ap-handler-gpt-*"}},
			"claude": {APIKeys: []string{"k-claude"}, Models: []string{"ap-handler-claude-*"}},
		},
		Client: sdkconfig.ClientConfig{Codex: sdkconfig.CodexClientConfig{OptimizeMultiAgentV2: true}},
	}
}

func registerProfileHandlerModels(t *testing.T, clientID, provider string) {
	t.Helper()
	registry.GetGlobalRegistry().RegisterClient(clientID, provider, []*registry.ModelInfo{
		{ID: profileGPTModel, Object: "model", Description: "GPT model."},
		{ID: profileClaudeModel, Object: "model", Description: "Claude model."},
	})
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(clientID) })
}

// builtInCaller sets the identity the auth middleware leaves for a caller the
// built-in key check accepted, without attaching a profile.
func builtInCaller(c *gin.Context, key string) {
	c.Set("userApiKey", key)
	c.Set("accessProvider", sdkaccess.DefaultAccessProviderName)
	ctx := usage.WithAccessProvider(usage.WithAPIKey(c.Request.Context(), key), sdkaccess.DefaultAccessProviderName)
	c.Request = c.Request.WithContext(ctx)
}

func TestOpenAIResponsesModelsAppliesTheProfile(t *testing.T) {
	gin.SetMode(gin.TestMode)
	registerProfileHandlerModels(t, "access-profile-responses-models", "openai")

	list := func(cfg *sdkconfig.SDKConfig, key string) *httptest.ResponseRecorder {
		handler := NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(cfg, nil))
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		builtInCaller(c, key)
		handler.OpenAIResponsesModels(c)
		return recorder
	}
	ids := func(body []byte) string {
		var names []string
		ojson.GetBytes(body, "data").ForEach(func(_, entry ojson.Result) bool {
			names = append(names, entry.Get("id").String())
			return true
		})
		return strings.Join(names, ",")
	}

	rr := list(profileHandlerConfig(), "k-gpt")
	if rr.Code != http.StatusOK || ids(rr.Body.Bytes()) != profileGPTModel {
		t.Fatalf("restricted list: %d %s", rr.Code, rr.Body.String())
	}
	if ojson.GetBytes(rr.Body.Bytes(), "object").String() != "list" {
		t.Errorf("object member must be kept: %s", rr.Body.String())
	}

	plain := list(&sdkconfig.SDKConfig{APIKeys: []string{"k-gpt"}}, "k-gpt")
	if !strings.Contains(ids(plain.Body.Bytes()), profileClaudeModel) || !strings.Contains(ids(plain.Body.Bytes()), profileGPTModel) {
		t.Fatalf("without profiles every model is listed: %s", plain.Body.String())
	}
}

func TestPrepareCodexMultiAgentV2ToolsUsesTheCallerProfile(t *testing.T) {
	gin.SetMode(gin.TestMode)
	registerProfileHandlerModels(t, "access-profile-responses-agents", "openai")
	handler := NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(profileHandlerConfig(), nil))
	payload := []byte(`{"tools":[{"type":"namespace","name":"collaboration","tools":[{"type":"function","name":"spawn_agent","description":"Spawns an agent.","parameters":{"properties":{"message":{"encrypted":true}}}}]}]}`)

	describe := func(key string) string {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Request.Header.Set("User-Agent", "codex_cli_rs/0.144.1")
		builtInCaller(c, key)
		return ojson.GetBytes(handler.prepareCodexMultiAgentV2Tools(c, payload), "tools.0.tools.0.description").String()
	}
	gpt, claude := describe("k-gpt"), describe("k-claude")
	if !strings.Contains(gpt, profileGPTModel) || strings.Contains(gpt, profileClaudeModel) {
		t.Errorf("gpt caller description: %q", gpt)
	}
	if !strings.Contains(claude, profileClaudeModel) || strings.Contains(claude, profileGPTModel) {
		t.Errorf("claude caller description: %q", claude)
	}
}

// switchingProfileProvider stands in for the built-in key check and attaches the
// profile currently set, so a test can change it between turns. With no patterns
// set it attaches none, as the check does for a snapshot without profiles. calls
// counts its authentications. A non-empty name makes it stand in for another access
// provider under that name instead.
type switchingProfileProvider struct {
	mu       sync.Mutex
	patterns string
	name     string
	calls    atomic.Int32
}

func (p *switchingProfileProvider) Identifier() string {
	if p.name != "" {
		return p.name
	}
	return sdkaccess.DefaultAccessProviderName
}

func (p *switchingProfileProvider) set(patterns string) {
	p.mu.Lock()
	p.patterns = patterns
	p.mu.Unlock()
}

func (p *switchingProfileProvider) Authenticate(context.Context, *http.Request) (*sdkaccess.Result, *sdkaccess.AuthError) {
	p.calls.Add(1)
	p.mu.Lock()
	defer p.mu.Unlock()
	metadata := map[string]string{"source": "authorization"}
	if p.patterns != "" {
		metadata[accessprofile.MetadataKey] = p.patterns
	}
	return &sdkaccess.Result{Provider: p.Identifier(), Principal: "k-gpt", Metadata: metadata}, nil
}

func TestResponsesWebsocketFiltersAgentListWithEachTurnsProfile(t *testing.T) {
	gin.SetMode(gin.TestMode)
	executor := &websocketDirectCaptureExecutor{}
	manager := coreauth.NewManager(nil, nil, nil)
	manager.RegisterExecutor(executor)
	auth := &coreauth.Auth{ID: "access-profile-ws-auth", Provider: "codex", Status: coreauth.StatusActive, ProxyURL: "direct"}
	if _, errRegister := manager.Register(context.Background(), auth); errRegister != nil {
		t.Fatalf("Register auth: %v", errRegister)
	}
	registerProfileHandlerModels(t, auth.ID, auth.Provider)

	provider := &switchingProfileProvider{patterns: `["ap-handler-gpt-*"]`}
	access := sdkaccess.NewManager()
	access.SetProviders([]sdkaccess.Provider{provider})
	handler := NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(profileHandlerConfig(), manager))
	handler.AccessManager = access
	router := gin.New()
	router.GET("/v1/responses", func(c *gin.Context) {
		result, authErr := access.Authenticate(c.Request.Context(), c.Request)
		if authErr != nil {
			c.AbortWithStatusJSON(authErr.HTTPStatusCode(), gin.H{"error": authErr.Message})
			return
		}
		c.Set("accessMetadata", result.Metadata)
		builtInCaller(c, result.Principal)
		c.Next()
	}, handler.ResponsesWebsocket)
	server := httptest.NewServer(router)
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/v1/responses"
	conn, _, errDial := websocket.DefaultDialer.Dial(wsURL, http.Header{"User-Agent": []string{"codex_cli_rs/0.144.1"}, "Authorization": []string{"Bearer k-gpt"}})
	if errDial != nil {
		t.Fatalf("dial websocket: %v", errDial)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))

	// Each turn names a model its own profile allows, so the request check passes it.
	send := func(model string) {
		t.Helper()
		turn := fmt.Sprintf(`{"type":"response.create","model":%q,"input":[],"tools":[{"type":"namespace","name":"collaboration","tools":[{"type":"function","name":"spawn_agent","description":"Spawns an agent.","parameters":{"properties":{"message":{"encrypted":true}}}}]}]}`, model)
		if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(turn)); errWrite != nil {
			t.Fatalf("write websocket request: %v", errWrite)
		}
		if _, _, errRead := conn.ReadMessage(); errRead != nil {
			t.Fatalf("read websocket response: %v", errRead)
		}
	}
	send(profileGPTModel)
	provider.set(`["ap-handler-claude-*"]`)
	send(profileClaudeModel)

	payloads := executor.Payloads()
	if len(payloads) != 2 {
		t.Fatalf("captured payload count = %d, want 2", len(payloads))
	}
	first := ojson.GetBytes(payloads[0], "tools.0.tools.0.description").String()
	second := ojson.GetBytes(payloads[1], "tools.0.tools.0.description").String()
	if !strings.Contains(first, profileGPTModel) || strings.Contains(first, profileClaudeModel) {
		t.Errorf("turn 1 description: %q", first)
	}
	if !strings.Contains(second, profileClaudeModel) || strings.Contains(second, profileGPTModel) {
		t.Errorf("turn 2 description: %q", second)
	}
}

func TestAuthenticateResponsesWebsocketTurnOnNilHandler(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	principal, errAuth := (*OpenAIResponsesAPIHandler)(nil).authenticateResponsesWebsocketTurn(nil, req, []byte("{}"), "m", false)
	if principal != "" || errAuth != nil {
		t.Fatalf("principal = %q, error = %#v", principal, errAuth)
	}
}

// profileCallerContext returns a gin context for a caller the built-in key check
// accepted with key, with no profile attached.
func profileCallerContext(key string) *gin.Context {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	builtInCaller(c, key)
	return c
}

func TestCallerProfileResolvesFromTheCurrentConfig(t *testing.T) {
	handler := NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(profileHandlerConfig(), nil))
	profile := handler.callerProfile(profileCallerContext("k-gpt"))
	if !profile.Allows(profileGPTModel) || profile.Allows(profileClaudeModel) {
		t.Fatalf("caller profile of k-gpt allows gpt=%v claude=%v", profile.Allows(profileGPTModel), profile.Allows(profileClaudeModel))
	}
}

// The profile a connection was authenticated with still limits its steering frames
// after a reload lifts the restriction from the caller's key.
func TestSteerModelCheckKeepsTheConnectionProfileAfterReload(t *testing.T) {
	handler := NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(profileHandlerConfig(), nil))
	check := handler.newSteerModelCheck(profileCallerContext("k-gpt"), true)
	handler.UpdateClients(&sdkconfig.SDKConfig{APIKeys: []string{"k-gpt"}})

	if errMsg := check.refuse([]byte(`{"type":"response.steer","model":"` + profileClaudeModel + `","input":"x"}`)); errMsg == nil {
		t.Fatal("steering frame naming a model outside the connection profile was not refused")
	}
}

// A frame that is not valid JSON is left to the input reader as before, even when it
// reads as a steering frame naming a disallowed model.
func TestSteerModelCheckIgnoresMalformedFrame(t *testing.T) {
	handler := NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(profileHandlerConfig(), nil))
	check := handler.newSteerModelCheck(profileCallerContext("k-gpt"), true)

	if errMsg := check.refuse([]byte(`{"type":"response.steer","model":"` + profileClaudeModel + `"`)); errMsg != nil {
		t.Fatalf("malformed frame refused: %#v", errMsg)
	}
	if errMsg := check.refuse([]byte(`{"type":"response.steer","model":"` + profileClaudeModel + `"}`)); errMsg == nil {
		t.Fatal("well-formed frame naming a disallowed model was not refused")
	}
}
