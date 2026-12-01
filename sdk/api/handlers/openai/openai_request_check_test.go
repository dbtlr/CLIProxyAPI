package openai

import (
	"bytes"
	"context"
	"errors"
	"mime/multipart"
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
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	runtimeexecutor "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	sdkaccess "github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	sdkconfig "github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

const requestCheckWebsocketModel = "rc-ws-model"

// steeringProfileHarness runs a Responses WebSocket with Codex response steering
// against a fake upstream, behind an access provider whose profile a test can switch.
type steeringProfileHarness struct {
	provider        *switchingProfileProvider
	upstreamCreates atomic.Int32
	upstreamSteers  atomic.Int32
	// steered receives each response.steer frame the upstream reads.
	steered chan string
	url     string
	handler *handlers.BaseAPIHandler
}

func newSteeringProfileHarness(t *testing.T, patterns string) *steeringProfileHarness {
	t.Helper()
	gin.SetMode(gin.TestMode)
	harness := &steeringProfileHarness{provider: &switchingProfileProvider{patterns: patterns}, steered: make(chan string, 8)}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, errUpgrade := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if errUpgrade != nil {
			t.Error(errUpgrade)
			return
		}
		defer func() { _ = c.Close() }()
		for {
			_, raw, errRead := c.ReadMessage()
			if errRead != nil {
				return
			}
			if ojson.GetBytesNoCopy(raw, "type").String() == "response.steer" {
				harness.upstreamSteers.Add(1)
				harness.steered <- string(raw)
				continue
			}
			harness.upstreamCreates.Add(1)
			_ = c.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"r1"}}`))
			_ = c.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"r1","output":[]}}`))
		}
	}))
	t.Cleanup(upstream.Close)

	cfg := &config.Config{}
	cfg.Codex.ResponseSteering = true
	cfg.CodexResponseSteering = true
	manager := coreauth.NewManager(nil, nil, nil)
	manager.SetConfig(cfg)
	manager.RegisterExecutor(runtimeexecutor.NewCodexAutoExecutor(cfg))
	id := "request-check-steering-" + t.Name()
	if _, errRegister := manager.Register(context.Background(), &coreauth.Auth{
		ID:         id,
		Provider:   "codex",
		Status:     coreauth.StatusActive,
		Attributes: map[string]string{"base_url": upstream.URL, "websockets": "true"},
		Metadata:   map[string]any{"access_token": "test-token"},
	}); errRegister != nil {
		t.Fatal(errRegister)
	}
	registry.GetGlobalRegistry().RegisterClient(id, "codex", []*registry.ModelInfo{{ID: requestCheckWebsocketModel}})
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(id) })

	cfg.APIKeys = []string{"k-gpt"}
	access := sdkaccess.NewManager()
	access.SetProviders([]sdkaccess.Provider{harness.provider})
	harness.handler = handlers.NewBaseAPIHandlers(&cfg.SDKConfig, manager)
	h := NewOpenAIResponsesAPIHandler(harness.handler)
	h.AccessManager = access
	router := gin.New()
	// The upgrade is authenticated as the server's auth middleware does.
	router.GET("/v1/responses", func(c *gin.Context) {
		result, authErr := access.Authenticate(c.Request.Context(), c.Request)
		if authErr != nil {
			c.AbortWithStatus(authErr.HTTPStatusCode())
			return
		}
		c.Set("accessMetadata", result.Metadata)
		c.Set("userApiKey", result.Principal)
		c.Set("accessProvider", result.Provider)
		c.Request = c.Request.WithContext(usage.WithAccessProvider(usage.WithAPIKey(c.Request.Context(), result.Principal), result.Provider))
		c.Next()
	}, h.ResponsesWebsocket)
	downstream := httptest.NewServer(router)
	t.Cleanup(downstream.Close)
	harness.url = "ws" + strings.TrimPrefix(downstream.URL, "http") + "/v1/responses"
	return harness
}

func (h *steeringProfileHarness) dial(t *testing.T) *websocket.Conn {
	t.Helper()
	conn, _, errDial := websocket.DefaultDialer.Dial(h.url, http.Header{"Authorization": []string{"Bearer k-gpt"}})
	if errDial != nil {
		t.Fatal(errDial)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetReadDeadline(time.Now().Add(8 * time.Second))
	return conn
}

func writeTurn(t *testing.T, conn *websocket.Conn, payload string) {
	t.Helper()
	if errWrite := conn.WriteMessage(websocket.TextMessage, []byte(payload)); errWrite != nil {
		t.Fatal(errWrite)
	}
}

// readTurnOutcome returns the next message, or the read error text when the server
// closed the connection instead.
func readTurnOutcome(conn *websocket.Conn) string {
	_, msg, errRead := conn.ReadMessage()
	if errRead != nil {
		return "closed: " + errRead.Error()
	}
	return string(msg)
}

func expectUnknownModelEvent(t *testing.T, label, event, model string) {
	t.Helper()
	if ojson.Get(event, "type").String() != "error" || ojson.Get(event, "status").Int() != http.StatusBadRequest ||
		ojson.Get(event, "error.message").String() != "unknown provider for model "+model ||
		ojson.Get(event, "error.code").String() != "model_not_found" {
		t.Fatalf("%s: event = %s, want the unknown model error for %s", label, event, model)
	}
}

func openSteeringTurn(t *testing.T, harness *steeringProfileHarness) *websocket.Conn {
	t.Helper()
	conn := harness.dial(t)
	writeTurn(t, conn, `{"type":"response.create","model":"`+requestCheckWebsocketModel+`","input":[]}`)
	for i := 0; i < 2; i++ {
		if _, _, errRead := conn.ReadMessage(); errRead != nil {
			t.Fatal(errRead)
		}
	}
	if harness.upstreamCreates.Load() != 1 {
		t.Fatalf("upstream creates = %d, want 1", harness.upstreamCreates.Load())
	}
	return conn
}

func TestResponsesWebsocketRefusesFirstTurnOutsideProfileAsUnknownModel(t *testing.T) {
	harness := newSteeringProfileHarness(t, `["other-*"]`)
	refused := readTurnOutcome(func() *websocket.Conn {
		conn := harness.dial(t)
		writeTurn(t, conn, `{"type":"response.create","model":"`+requestCheckWebsocketModel+`","input":[]}`)
		return conn
	}())
	harness.provider.set(`["*"]`)
	unknown := readTurnOutcome(func() *websocket.Conn {
		conn := harness.dial(t)
		writeTurn(t, conn, `{"type":"response.create","model":"rc-ws-no-such-model","input":[]}`)
		return conn
	}())
	if refused != strings.ReplaceAll(unknown, "rc-ws-no-such-model", requestCheckWebsocketModel) {
		t.Fatalf("refused turn %q differs from unknown model %q", refused, unknown)
	}
	if harness.upstreamCreates.Load() != 0 {
		t.Fatalf("upstream creates = %d, want 0", harness.upstreamCreates.Load())
	}
}

func TestResponsesSteeringTurnRefusedAfterReloadRemovesModel(t *testing.T) {
	harness := newSteeringProfileHarness(t, `["rc-ws-*"]`)
	conn := openSteeringTurn(t, harness)

	harness.provider.set(`["other-*"]`)
	writeTurn(t, conn, `{"type":"response.steer","previous_response_id":"r1","input":"x"}`)
	expectUnknownModelEvent(t, "steer after reload", readTurnOutcome(conn), requestCheckWebsocketModel)
	if got := harness.upstreamSteers.Load(); got != 0 {
		t.Fatalf("upstream steers = %d, want 0", got)
	}
}

func TestResponsesSteeringTurnRefusedForItsOwnPayload(t *testing.T) {
	harness := newSteeringProfileHarness(t, `["rc-ws-*"]`)
	conn := openSteeringTurn(t, harness)

	for label, turn := range map[string]struct{ steer, named string }{
		"tool model":      {`{"type":"response.steer","previous_response_id":"r1","tools":[{"type":"image_generation","model":"gpt-image-2"}],"input":"x"}`, requestCheckWebsocketModel},
		"duplicate model": {`{"type":"response.steer","previous_response_id":"r1","model":"rc-ws-model","model":"gpt-5","input":"x"}`, requestCheckWebsocketModel},
		"case variant":    {`{"type":"response.steer","previous_response_id":"r1","Model":"gpt-5","input":"x"}`, requestCheckWebsocketModel},
		"own model":       {`{"type":"response.steer","previous_response_id":"r1","model":"gpt-5","input":"x"}`, "gpt-5"},
		"non-string":      {`{"type":"response.steer","previous_response_id":"r1","model":["rc-ws-model"],"input":"x"}`, `["rc-ws-model"]`},
	} {
		writeTurn(t, conn, turn.steer)
		expectUnknownModelEvent(t, label, readTurnOutcome(conn), turn.named)
	}
	if got := harness.upstreamSteers.Load(); got != 0 {
		t.Fatalf("upstream steers = %d, want 0", got)
	}
}

func TestResponsesSteeringTurnAllowedForRestrictedCaller(t *testing.T) {
	harness := newSteeringProfileHarness(t, `["rc-ws-*"]`)
	conn := openSteeringTurn(t, harness)

	for label, steer := range map[string]string{
		"no model":     `{"type":"response.steer","previous_response_id":"r1","input":"x"}`,
		"stream model": `{"type":"response.steer","previous_response_id":"r1","model":"` + requestCheckWebsocketModel + `","input":"x"}`,
	} {
		writeTurn(t, conn, steer)
		select {
		case forwarded := <-harness.steered:
			if !strings.Contains(forwarded, `"input":"x"`) {
				t.Fatalf("%s: forwarded frame %s", label, forwarded)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: allowed steering turn did not reach upstream", label)
		}
	}
}

// expectSteerForwarded waits for the upstream to read a steering frame and returns it.
func expectSteerForwarded(t *testing.T, harness *steeringProfileHarness, label string) string {
	t.Helper()
	select {
	case forwarded := <-harness.steered:
		return forwarded
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: allowed steering turn did not reach upstream", label)
		return ""
	}
}

func TestResponsesSteeringFrameOwnModelCheckedRightAfterFirstCreate(t *testing.T) {
	harness := newSteeringProfileHarness(t, `["rc-ws-*"]`)
	conn := harness.dial(t)
	writeTurn(t, conn, `{"type":"response.create","model":"`+requestCheckWebsocketModel+`","input":[]}`)
	writeTurn(t, conn, `{"type":"response.steer","previous_response_id":"r1","model":"gpt-5","input":"x"}`)
	for i := 0; i < 3; i++ {
		event := readTurnOutcome(conn)
		if ojson.Get(event, "type").String() == "error" {
			expectUnknownModelEvent(t, "steer right after create", event, "gpt-5")
			break
		}
		if i == 2 {
			t.Fatalf("no refusal for the steering frame, last event %s", event)
		}
	}
	select {
	case forwarded := <-harness.steered:
		t.Fatalf("refused steering frame reached upstream: %s", forwarded)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestResponsesSteeringFrameNamingStreamModelForwarded(t *testing.T) {
	for label, model := range map[string]string{
		"same name":         requestCheckWebsocketModel,
		"different case":    strings.ToUpper(requestCheckWebsocketModel),
		"surrounding space": " " + requestCheckWebsocketModel + " ",
	} {
		t.Run(label, func(t *testing.T) {
			harness := newSteeringProfileHarness(t, `["rc-ws-*"]`)
			conn := harness.dial(t)
			writeTurn(t, conn, `{"type":"response.create","model":"`+requestCheckWebsocketModel+`","input":[]}`)
			writeTurn(t, conn, `{"type":"response.steer","previous_response_id":"r1","model":"`+model+`","input":"x"}`)
			forwarded := expectSteerForwarded(t, harness, label)
			if !strings.Contains(forwarded, `"input":"x"`) {
				t.Fatalf("forwarded frame %s", forwarded)
			}
		})
	}
}

func TestResponsesSteeringFrameWithoutProfilesAuthenticatesOnce(t *testing.T) {
	harness := newSteeringProfileHarness(t, "")
	conn := openSteeringTurn(t, harness)
	before := harness.provider.calls.Load()

	writeTurn(t, conn, `{"type":"response.steer","previous_response_id":"r1","model":"gpt-5","input":"x"}`)
	forwarded := expectSteerForwarded(t, harness, "no profiles")
	if ojson.Get(forwarded, "model").String() != "gpt-5" || ojson.Get(forwarded, "input").String() != "x" {
		t.Fatalf("forwarded frame %s", forwarded)
	}
	if got := harness.provider.calls.Load() - before; got != 1 {
		t.Fatalf("authentications for the steering frame = %d, want 1", got)
	}
}

func TestResponsesSteeringFrameOwnModelRefusedAfterReloadRestrictsKey(t *testing.T) {
	harness := newSteeringProfileHarness(t, "")
	conn := openSteeringTurn(t, harness)

	restricted := *harness.handler.CurrentConfig()
	restricted.AccessProfiles = map[string]config.AccessProfile{"ws": {APIKeys: []string{"k-gpt"}, Models: []string{"rc-ws-*"}}}
	harness.handler.UpdateClients(&restricted)

	writeTurn(t, conn, `{"type":"response.steer","previous_response_id":"r1","model":"gpt-5","input":"x"}`)
	expectUnknownModelEvent(t, "steer after reload", readTurnOutcome(conn), "gpt-5")
	if got := harness.upstreamSteers.Load(); got != 0 {
		t.Fatalf("upstream steers = %d, want 0", got)
	}
}

// expectSteerNotForwarded fails when the upstream reads a steering frame soon.
func expectSteerNotForwarded(t *testing.T, harness *steeringProfileHarness, label string) {
	t.Helper()
	select {
	case forwarded := <-harness.steered:
		t.Fatalf("%s: refused steering frame reached upstream: %s", label, forwarded)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestResponsesSteeringFrameNamingModelOfRefusedCreateRefused(t *testing.T) {
	for label, create := range map[string]string{
		"forbidden tool": `{"type":"response.create","model":"gpt-5","tools":[{"type":"image_generation","model":"gpt-image-2"}],"input":[]}`,
		"case variant":   `{"type":"response.create","model":"gpt-5","Model":"rc-ws-model","input":[]}`,
	} {
		t.Run(label, func(t *testing.T) {
			harness := newSteeringProfileHarness(t, `["rc-ws-*"]`)
			conn := openSteeringTurn(t, harness)
			writeTurn(t, conn, create)
			if event := readTurnOutcome(conn); ojson.Get(event, "type").String() != "error" {
				t.Fatalf("create outcome = %s, want an error", event)
			}
			writeTurn(t, conn, `{"type":"response.steer","previous_response_id":"r1","model":"gpt-5","input":"x"}`)
			expectUnknownModelEvent(t, "steer after refused create", readTurnOutcome(conn), "gpt-5")
			expectSteerNotForwarded(t, harness, label)
		})
	}
}

func TestResponsesSteeringFrameCheckedOnProfileAfterReloadRestrictsKey(t *testing.T) {
	harness := newSteeringProfileHarness(t, "")
	conn := openSteeringTurn(t, harness)

	restricted := *harness.handler.CurrentConfig()
	restricted.AccessProfiles = map[string]config.AccessProfile{"ws": {APIKeys: []string{"k-gpt"}, Models: []string{"rc-ws-*"}}}
	harness.handler.UpdateClients(&restricted)

	writeTurn(t, conn, `{"type":"response.steer","previous_response_id":"r1","model":"`+requestCheckWebsocketModel+`","input":"x"}`)
	expectSteerForwarded(t, harness, "stream model after reload")
	writeTurn(t, conn, `{"type":"response.steer","previous_response_id":"r1","model":"gpt-5","input":"x"}`)
	expectUnknownModelEvent(t, "disallowed model after reload", readTurnOutcome(conn), "gpt-5")
	expectSteerNotForwarded(t, harness, "disallowed model after reload")
}

func TestResponsesSteeringFrameOfAnotherProviderUsesDefaultProfile(t *testing.T) {
	harness := newSteeringProfileHarness(t, "")
	harness.provider.name = "plugin:acme:keys"
	profiles := *harness.handler.CurrentConfig()
	// The principal "k-gpt" is also a built-in key whose profile does not allow gpt-5.
	profiles.AccessProfiles = map[string]config.AccessProfile{
		"ws":      {APIKeys: []string{"k-gpt"}, Models: []string{"rc-ws-*"}},
		"default": {Models: []string{"rc-ws-*", "gpt-5"}},
	}
	harness.handler.UpdateClients(&profiles)
	conn := openSteeringTurn(t, harness)

	writeTurn(t, conn, `{"type":"response.steer","previous_response_id":"r1","model":"gpt-5","input":"x"}`)
	expectSteerForwarded(t, harness, "model the default profile allows")
	writeTurn(t, conn, `{"type":"response.steer","previous_response_id":"r1","model":"gpt-4o","input":"x"}`)
	expectUnknownModelEvent(t, "model outside the default profile", readTurnOutcome(conn), "gpt-4o")
	expectSteerNotForwarded(t, harness, "model outside the default profile")
}

func TestResponsesSteeringFrameModelCheckedWithoutThinkingSuffix(t *testing.T) {
	harness := newSteeringProfileHarness(t, `["`+requestCheckWebsocketModel+`"]`)
	conn := openSteeringTurn(t, harness)

	writeTurn(t, conn, `{"type":"response.steer","previous_response_id":"r1","model":"`+requestCheckWebsocketModel+`(high)","input":"x"}`)
	expectSteerForwarded(t, harness, "allowed model with a suffix")
	writeTurn(t, conn, `{"type":"response.steer","previous_response_id":"r1","model":"gpt-5(high)","input":"x"}`)
	expectUnknownModelEvent(t, "disallowed model with a suffix", readTurnOutcome(conn), "gpt-5(high)")
	expectSteerNotForwarded(t, harness, "disallowed model with a suffix")
}

func TestResponsesSteeringFrameNonStringModelNamedByItsJSON(t *testing.T) {
	harness := newSteeringProfileHarness(t, `["rc-ws-*"]`)
	conn := openSteeringTurn(t, harness)

	for label, model := range map[string]string{"null": `null`, "number": `5`, "array": `["rc-ws-model"]`} {
		writeTurn(t, conn, `{"type":"response.steer","previous_response_id":"r1","model":`+model+`,"input":"x"}`)
		expectUnknownModelEvent(t, label, readTurnOutcome(conn), model)
	}
	expectSteerNotForwarded(t, harness, "non-string model")
}

const mediaCheckProvider = "mediachecktest"

// mediaCheckExecutor records every upstream call of the media routes.
type mediaCheckExecutor struct {
	calls  atomic.Int32
	mu     sync.Mutex
	models []string
}

func (e *mediaCheckExecutor) Identifier() string { return mediaCheckProvider }

func (e *mediaCheckExecutor) Execute(_ context.Context, _ *coreauth.Auth, req coreexecutor.Request, _ coreexecutor.Options) (coreexecutor.Response, error) {
	e.calls.Add(1)
	e.mu.Lock()
	e.models = append(e.models, req.Model)
	e.mu.Unlock()
	return coreexecutor.Response{Payload: []byte(`{"data":[]}`)}, nil
}

func (e *mediaCheckExecutor) ExecuteStream(context.Context, *coreauth.Auth, coreexecutor.Request, coreexecutor.Options) (*coreexecutor.StreamResult, error) {
	return nil, errors.New("not implemented")
}

func (e *mediaCheckExecutor) CountTokens(context.Context, *coreauth.Auth, coreexecutor.Request, coreexecutor.Options) (coreexecutor.Response, error) {
	return coreexecutor.Response{}, errors.New("not implemented")
}

func (e *mediaCheckExecutor) Refresh(_ context.Context, auth *coreauth.Auth) (*coreauth.Auth, error) {
	return auth, nil
}

func (e *mediaCheckExecutor) HttpRequest(context.Context, *coreauth.Auth, *http.Request) (*http.Response, error) {
	return nil, errors.New("not implemented")
}

// mediaCheckHarness serves the media routes for callers the built-in key check
// accepted, with the profiles of cfg and an upstream that records its calls.
type mediaCheckHarness struct {
	exec     *mediaCheckExecutor
	cfg      *sdkconfig.SDKConfig
	router   *gin.Engine
	clientID string
}

func newMediaCheckHarness(t *testing.T, models ...*registry.ModelInfo) *mediaCheckHarness {
	t.Helper()
	gin.SetMode(gin.TestMode)
	harness := &mediaCheckHarness{
		exec: &mediaCheckExecutor{},
		cfg: &sdkconfig.SDKConfig{
			APIKeys: []string{"k-limited", "k-all"},
			AccessProfiles: map[string]config.AccessProfile{
				"limited": {APIKeys: []string{"k-limited"}, Models: []string{"allowed-*"}},
			},
		},
		clientID: "media-check-" + t.Name(),
	}
	manager := coreauth.NewManager(nil, nil, nil)
	manager.RegisterExecutor(harness.exec)
	if _, errRegister := manager.Register(context.Background(), &coreauth.Auth{ID: harness.clientID, Provider: mediaCheckProvider, Status: coreauth.StatusActive}); errRegister != nil {
		t.Fatal(errRegister)
	}
	registry.GetGlobalRegistry().RegisterClient(harness.clientID, mediaCheckProvider, models)
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(harness.clientID) })

	h := NewOpenAIAPIHandler(handlers.NewBaseAPIHandlers(harness.cfg, manager))
	harness.router = gin.New()
	harness.router.Use(func(c *gin.Context) {
		builtInCaller(c, strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer "))
	})
	harness.router.POST("/v1/images/generations", h.ImagesGenerations)
	harness.router.POST("/v1/images/edits", h.ImagesEdits)
	harness.router.POST("/v1/audio/speech", h.AudioSpeech)
	harness.router.POST("/v1/videos", h.XAIVideosGenerations)
	harness.router.GET("/v1/videos/:request_id", h.XAIVideosRetrieve)
	harness.router.POST("/openai/v1/videos", h.VideosCreate)
	harness.router.GET("/openai/v1/videos/:video_id", h.VideosRetrieve)
	harness.router.GET("/openai/v1/videos/:video_id/content", h.VideosContent)
	return harness
}

func (h *mediaCheckHarness) allow(patterns ...string) {
	h.cfg.AccessProfiles["limited"] = config.AccessProfile{APIKeys: []string{"k-limited"}, Models: patterns}
}

func (h *mediaCheckHarness) unregister() {
	registry.GetGlobalRegistry().UnregisterClient(h.clientID)
}

func (h *mediaCheckHarness) serve(key, method, path, contentType string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rr := httptest.NewRecorder()
	h.router.ServeHTTP(rr, req)
	return rr
}

func (h *mediaCheckHarness) post(key, path, body string) *httptest.ResponseRecorder {
	return h.serve(key, http.MethodPost, path, "application/json", []byte(body))
}

func expectSameAnswer(t *testing.T, label string, refused, unknown *httptest.ResponseRecorder, refusedName, unknownName string) {
	t.Helper()
	if refused.Code != unknown.Code || refused.Body.String() != strings.ReplaceAll(unknown.Body.String(), unknownName, refusedName) {
		t.Errorf("%s: refused %d %s, unknown %d %s", label, refused.Code, refused.Body.String(), unknown.Code, unknown.Body.String())
	}
}

func TestImagesRequestCheckAnswersRoutingErrorForCodexImageModel(t *testing.T) {
	harness := newMediaCheckHarness(t, &registry.ModelInfo{ID: "gpt-image-2"})
	harness.allow("allowed-*")
	refused := harness.post("k-limited", "/v1/images/generations", `{"prompt":"a cat"}`)
	explicit := harness.post("k-limited", "/v1/images/generations", `{"model":"gpt-image-2","prompt":"a cat"}`)
	if harness.exec.calls.Load() != 0 {
		t.Fatal("a refused image model reached upstream")
	}
	harness.allow("gpt-image-2")
	if rr := harness.post("k-limited", "/v1/images/generations", `{"prompt":"a cat"}`); rr.Code != http.StatusOK || harness.exec.calls.Load() != 1 {
		t.Fatalf("default model inside the profile: %d %s", rr.Code, rr.Body.String())
	}
	harness.unregister()
	unknown := harness.post("k-all", "/v1/images/generations", `{"prompt":"a cat"}`)
	if unknown.Code != http.StatusBadRequest {
		t.Fatalf("unknown model answer: %d %s", unknown.Code, unknown.Body.String())
	}
	expectSameAnswer(t, "default model", refused, unknown, "gpt-image-2", "gpt-image-2")
	expectSameAnswer(t, "named model", explicit, unknown, "gpt-image-2", "gpt-image-2")
}

func TestImagesRequestCheckAnswersUnsupportedForServedImageModel(t *testing.T) {
	compat := &registry.ModelInfo{ID: "rc-compat-image", Type: registry.OpenAIImageModelType}
	harness := newMediaCheckHarness(t, compat)
	refused := harness.post("k-limited", "/v1/images/generations", `{"model":"rc-compat-image","prompt":"a cat"}`)
	if harness.exec.calls.Load() != 0 {
		t.Fatal("a refused image model reached upstream")
	}
	harness.allow("rc-compat-image")
	// The fake upstream returns no image, so only the upstream call is asserted.
	if rr := harness.post("k-limited", "/v1/images/generations", `{"model":"rc-compat-image","prompt":"a cat"}`); harness.exec.calls.Load() != 1 {
		t.Fatalf("allowed compat model did not reach upstream: %d %s", rr.Code, rr.Body.String())
	}
	harness.unregister()
	unknown := harness.post("k-all", "/v1/images/generations", `{"model":"rc-compat-image","prompt":"a cat"}`)
	expectSameAnswer(t, "compat model", refused, unknown, "rc-compat-image", "rc-compat-image")
	if !strings.Contains(unknown.Body.String(), "is not supported") {
		t.Fatalf("unknown compat model answer: %s", unknown.Body.String())
	}
}

// multipartImageEdit builds an image edit form. A field whose name starts with "file:"
// is written as a file part under the rest of the name.
func multipartImageEdit(t *testing.T, fields [][2]string) ([]byte, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, field := range fields {
		if name, isFile := strings.CutPrefix(field[0], "file:"); isFile {
			part, errCreate := writer.CreateFormFile(name, "model.txt")
			if errCreate != nil {
				t.Fatal(errCreate)
			}
			_, _ = part.Write([]byte(field[1]))
			continue
		}
		if errWrite := writer.WriteField(field[0], field[1]); errWrite != nil {
			t.Fatal(errWrite)
		}
	}
	part, errCreate := writer.CreateFormFile("image", "cat.png")
	if errCreate != nil {
		t.Fatal(errCreate)
	}
	_, _ = part.Write([]byte("\x89PNG\r\n\x1a\n"))
	if errClose := writer.Close(); errClose != nil {
		t.Fatal(errClose)
	}
	return body.Bytes(), writer.FormDataContentType()
}

func TestImagesEditRequestCheckRefusesAmbiguousModelField(t *testing.T) {
	harness := newMediaCheckHarness(t, &registry.ModelInfo{ID: "gpt-image-2"})
	harness.allow("gpt-image-2")
	for label, fields := range map[string][][2]string{
		"duplicate":    {{"model", "gpt-image-2"}, {"model", "rc-hidden"}, {"prompt", "a cat"}},
		"case variant": {{"model", "gpt-image-2"}, {"Model", "rc-hidden"}, {"prompt", "a cat"}},
		"file part":    {{"model", "gpt-image-2"}, {"file:model", "rc-hidden"}, {"prompt", "a cat"}},
		"file variant": {{"model", "gpt-image-2"}, {"file:Model", "rc-hidden"}, {"prompt", "a cat"}},
		"only a file":  {{"file:model", "rc-hidden"}, {"prompt", "a cat"}},
	} {
		body, contentType := multipartImageEdit(t, fields)
		before := harness.exec.calls.Load()
		rr := harness.serve("k-limited", http.MethodPost, "/v1/images/edits", contentType, body)
		if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "unknown provider for model gpt-image-2") {
			t.Errorf("%s: %d %s", label, rr.Code, rr.Body.String())
		}
		if harness.exec.calls.Load() != before {
			t.Fatalf("%s: reached upstream", label)
		}
		if rr := harness.serve("k-all", http.MethodPost, "/v1/images/edits", contentType, body); rr.Code != http.StatusOK {
			t.Errorf("%s unrestricted: %d %s", label, rr.Code, rr.Body.String())
		}
	}
	body, contentType := multipartImageEdit(t, [][2]string{{"model", "gpt-image-2"}, {"prompt", "a cat"}})
	if rr := harness.serve("k-limited", http.MethodPost, "/v1/images/edits", contentType, body); rr.Code != http.StatusOK {
		t.Errorf("single model field: %d %s", rr.Code, rr.Body.String())
	}
}

func TestSpeechRequestCheckChecksMappedModel(t *testing.T) {
	harness := newMediaCheckHarness(t, &registry.ModelInfo{ID: "grok-tts"})
	harness.allow("tts-1")
	refused := harness.post("k-limited", "/v1/audio/speech", `{"model":"tts-1","input":"hi","voice":"alloy"}`)
	if harness.exec.calls.Load() != 0 {
		t.Fatal("a refused speech model reached upstream")
	}
	harness.allow("grok-tts")
	for _, body := range []string{`{"model":"tts-1","input":"hi","voice":"alloy"}`, `{"input":"hi","voice":"alloy"}`} {
		if rr := harness.post("k-limited", "/v1/audio/speech", body); rr.Code != http.StatusOK {
			t.Fatalf("allowed speech %s: %d %s", body, rr.Code, rr.Body.String())
		}
	}
	harness.unregister()
	unknown := harness.post("k-all", "/v1/audio/speech", `{"model":"tts-1","input":"hi","voice":"alloy"}`)
	if !strings.Contains(unknown.Body.String(), "unknown provider for model grok-tts") {
		t.Fatalf("unknown speech answer: %d %s", unknown.Code, unknown.Body.String())
	}
	expectSameAnswer(t, "speech alias", refused, unknown, "grok-tts", "grok-tts")
}

func TestVideosRequestCheckChecksMappedModelAndSkipsRetrieval(t *testing.T) {
	harness := newMediaCheckHarness(t, &registry.ModelInfo{ID: "grok-imagine-video"})
	for _, request := range [][2]string{
		{"/v1/videos", `{"prompt":"a cat"}`},
		{"/openai/v1/videos", `{"prompt":"a cat"}`},
		{"/openai/v1/videos", `{"model":"sora-2","prompt":"a cat"}`},
	} {
		rr := harness.post("k-limited", request[0], request[1])
		if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "unknown provider for model grok-imagine-video") {
			t.Errorf("%s %s: %d %s", request[0], request[1], rr.Code, rr.Body.String())
		}
	}
	if harness.exec.calls.Load() != 0 {
		t.Fatal("a refused video model reached upstream")
	}
	for _, path := range []string{"/v1/videos/job-1", "/openai/v1/videos/job-1", "/openai/v1/videos/job-1/content"} {
		before := harness.exec.calls.Load()
		harness.serve("k-limited", http.MethodGet, path, "", nil)
		if harness.exec.calls.Load() != before+1 {
			t.Errorf("%s: retrieval did not reach upstream", path)
		}
	}
	harness.allow("grok-imagine-video")
	if rr := harness.post("k-limited", "/v1/videos", `{"prompt":"a cat"}`); rr.Code != http.StatusOK {
		t.Fatalf("allowed video: %d %s", rr.Code, rr.Body.String())
	}
}
