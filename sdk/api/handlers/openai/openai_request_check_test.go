package openai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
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
)

const requestCheckWebsocketModel = "rc-ws-model"

// steeringProfileHarness runs a Responses WebSocket with Codex response steering
// against a fake upstream, behind an access provider whose profile a test can switch.
type steeringProfileHarness struct {
	provider        *switchingProfileProvider
	upstreamCreates atomic.Int32
	upstreamSteers  atomic.Int32
	url             string
}

func newSteeringProfileHarness(t *testing.T, patterns string) *steeringProfileHarness {
	t.Helper()
	gin.SetMode(gin.TestMode)
	harness := &steeringProfileHarness{provider: &switchingProfileProvider{patterns: patterns}}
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

	access := sdkaccess.NewManager()
	access.SetProviders([]sdkaccess.Provider{harness.provider})
	h := NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(&cfg.SDKConfig, manager))
	h.AccessManager = access
	router := gin.New()
	router.GET("/v1/responses", h.ResponsesWebsocket)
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

	for label, steer := range map[string]string{
		"tool model":      `{"type":"response.steer","previous_response_id":"r1","tools":[{"type":"image_generation","model":"gpt-image-2"}],"input":"x"}`,
		"duplicate model": `{"type":"response.steer","previous_response_id":"r1","model":"rc-ws-model","model":"gpt-5","input":"x"}`,
		"case variant":    `{"type":"response.steer","previous_response_id":"r1","Model":"gpt-5","input":"x"}`,
	} {
		writeTurn(t, conn, steer)
		expectUnknownModelEvent(t, label, readTurnOutcome(conn), requestCheckWebsocketModel)
	}
	if got := harness.upstreamSteers.Load(); got != 0 {
		t.Fatalf("upstream steers = %d, want 0", got)
	}
}
