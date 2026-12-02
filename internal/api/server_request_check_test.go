package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/access"
	proxyconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdkconfig "github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

const (
	serverCheckProvider = "serverchecktest"
	routeRefusalBody    = `{"error":{"message":"this endpoint is not available for this API key","type":"permission_error","code":"access_profile_denied"}}`
)

// serverCheckExecutor records every upstream call.
type serverCheckExecutor struct {
	calls atomic.Int32
}

func (e *serverCheckExecutor) Identifier() string { return serverCheckProvider }

func (e *serverCheckExecutor) Execute(context.Context, *auth.Auth, coreexecutor.Request, coreexecutor.Options) (coreexecutor.Response, error) {
	e.calls.Add(1)
	return coreexecutor.Response{Payload: []byte(`{}`)}, nil
}

func (e *serverCheckExecutor) ExecuteStream(context.Context, *auth.Auth, coreexecutor.Request, coreexecutor.Options) (*coreexecutor.StreamResult, error) {
	e.calls.Add(1)
	chunks := make(chan coreexecutor.StreamChunk, 1)
	chunks <- coreexecutor.StreamChunk{Payload: []byte(`data: {}`)}
	close(chunks)
	return &coreexecutor.StreamResult{Chunks: chunks}, nil
}

func (e *serverCheckExecutor) CountTokens(context.Context, *auth.Auth, coreexecutor.Request, coreexecutor.Options) (coreexecutor.Response, error) {
	e.calls.Add(1)
	return coreexecutor.Response{Payload: []byte(`{}`)}, nil
}

func (e *serverCheckExecutor) Refresh(_ context.Context, a *auth.Auth) (*auth.Auth, error) {
	return a, nil
}

func (e *serverCheckExecutor) HttpRequest(context.Context, *auth.Auth, *http.Request) (*http.Response, error) {
	return nil, errors.New("not implemented")
}

// newRequestCheckServer returns a server whose built-in key check knows k-limited,
// limited to "rc-allowed*", k-exact, limited to "rc-allowed", and k-all, with no
// profile. The hidden model is
// registered under hiddenClient so a test can remove it.
func newRequestCheckServer(t *testing.T) (*Server, *serverCheckExecutor, string) {
	t.Helper()
	cfg := &proxyconfig.Config{SDKConfig: sdkconfig.SDKConfig{
		APIKeys: []string{"k-limited", "k-exact", "k-all"},
		AccessProfiles: map[string]proxyconfig.AccessProfile{
			"limited": {APIKeys: []string{"k-limited"}, Models: []string{"rc-allowed*"}},
			"exact":   {APIKeys: []string{"k-exact"}, Models: []string{"rc-allowed"}},
		},
	}}
	server := newTestServerWithConfig(t, cfg)
	if _, errApply := access.ApplyAccessProviders(server.accessManager, nil, cfg); errApply != nil {
		t.Fatalf("apply access providers: %v", errApply)
	}
	exec := &serverCheckExecutor{}
	server.handlers.AuthManager.RegisterExecutor(exec)
	authID := "server-check-" + t.Name()
	if _, errRegister := server.handlers.AuthManager.Register(context.Background(), &auth.Auth{ID: authID, Provider: serverCheckProvider, Status: auth.StatusActive}); errRegister != nil {
		t.Fatalf("register auth: %v", errRegister)
	}
	hiddenClient := authID + "-hidden"
	registry.GetGlobalRegistry().RegisterClient(authID, serverCheckProvider, []*registry.ModelInfo{{ID: "rc-allowed"}})
	registry.GetGlobalRegistry().RegisterClient(hiddenClient, serverCheckProvider, []*registry.ModelInfo{{ID: "rc-hidden"}})
	t.Cleanup(func() {
		registry.GetGlobalRegistry().UnregisterClient(authID)
		registry.GetGlobalRegistry().UnregisterClient(hiddenClient)
	})
	return server, exec, hiddenClient
}

func serveAs(server *Server, key, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rr := httptest.NewRecorder()
	server.engine.ServeHTTP(rr, req)
	return rr
}

// modelRoute is one route that names a model, with MODEL standing for the name.
type modelRoute struct {
	path string
	body string
}

func (r modelRoute) with(model string) (string, string) {
	return strings.ReplaceAll(r.path, "MODEL", model), strings.ReplaceAll(r.body, "MODEL", model)
}

var modelRoutes = []modelRoute{
	{"/v1/chat/completions", `{"model":"MODEL","messages":[{"role":"user","content":"hi"}]}`},
	{"/v1/chat/completions", `{"model":"MODEL","stream":true,"messages":[{"role":"user","content":"hi"}]}`},
	{"/v1/completions", `{"model":"MODEL","prompt":"hi"}`},
	{"/v1/completions", `{"model":"MODEL","stream":true,"prompt":"hi"}`},
	{"/v1/messages", `{"model":"MODEL","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`},
	{"/v1/messages", `{"model":"MODEL","max_tokens":8,"stream":true,"messages":[{"role":"user","content":"hi"}]}`},
	{"/v1/messages/count_tokens", `{"model":"MODEL","messages":[{"role":"user","content":"hi"}]}`},
	{"/v1/responses", `{"model":"MODEL","input":"hi"}`},
	{"/v1/responses", `{"model":"MODEL","stream":true,"input":"hi"}`},
	{"/v1/responses/compact", `{"model":"MODEL","input":"hi"}`},
	{"/v1beta/models/MODEL:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
	{"/v1beta/models/MODEL:streamGenerateContent?alt=sse", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
	{"/v1beta/models/MODEL:countTokens", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
}

func TestServerRefusesModelOutsideProfileAsUnknownModel(t *testing.T) {
	server, exec, hiddenClient := newRequestCheckServer(t)

	refused := make([]*httptest.ResponseRecorder, len(modelRoutes))
	for i, route := range modelRoutes {
		path, body := route.with("rc-hidden")
		refused[i] = serveAs(server, "k-limited", http.MethodPost, path, body)
	}
	if got := exec.calls.Load(); got != 0 {
		t.Fatalf("upstream calls for refused models = %d, want 0", got)
	}
	for _, route := range modelRoutes {
		for _, model := range []string{"rc-allowed", "rc-allowed(high)"} {
			path, body := route.with(model)
			before := exec.calls.Load()
			rr := serveAs(server, "k-limited", http.MethodPost, path, body)
			if exec.calls.Load() == before {
				t.Errorf("%s %s: allowed model did not reach upstream: %d %s", path, model, rr.Code, rr.Body.String())
			}
		}
	}

	registry.GetGlobalRegistry().UnregisterClient(hiddenClient)
	for i, route := range modelRoutes {
		path, body := route.with("rc-hidden")
		unknown := serveAs(server, "k-all", http.MethodPost, path, body)
		if refused[i].Code != unknown.Code || refused[i].Body.String() != unknown.Body.String() {
			t.Errorf("%s %s: refused %d %q, unknown %d %q", path, body, refused[i].Code, refused[i].Body.String(), unknown.Code, unknown.Body.String())
		}
		if unknown.Code != http.StatusBadRequest || !strings.Contains(unknown.Body.String(), "rc-hidden") {
			t.Errorf("%s: unknown model answer %d %q", path, unknown.Code, unknown.Body.String())
		}
	}
}

func TestServerRefusedRoutesAnswerRestrictedCallerWithRouteResponse(t *testing.T) {
	server, _, _ := newRequestCheckServer(t)
	routes := [][2]string{
		{http.MethodPost, "/v1/live"},
		{http.MethodGet, "/v1/live/call-1"},
		{http.MethodGet, "/v1/realtime"},
		{http.MethodPost, "/v1/realtime"},
		{http.MethodPost, "/v1/realtime/calls"},
		{http.MethodGet, "/v1/realtime/calls/call-1"},
		{http.MethodPost, "/v1/realtime/client_secrets"},
		{http.MethodPost, "/v1/realtime/sessions"},
		{http.MethodPost, "/v1/realtime/transcription_sessions"},
		{http.MethodGet, "/v1/realtime/translations"},
		{http.MethodPost, "/v1/realtime/translations"},
		{http.MethodPost, "/v1/realtime/translations/client_secrets"},
		{http.MethodPost, "/v1/realtime/calls/call-1/hangup"},
		{http.MethodPost, "/v1/realtime/calls/call-1/accept"},
		{http.MethodPost, "/v1/realtime/calls/call-1/reject"},
		{http.MethodPost, "/v1/realtime/calls/call-1/refer"},
		{http.MethodGet, "/muse-code/config"},
		{http.MethodPost, "/muse-code/search"},
		{http.MethodPost, "/muse-code/browser_open"},
	}
	for _, route := range routes {
		rr := serveAs(server, "k-limited", route[0], route[1], `{"model":"rc-allowed"}`)
		if rr.Code != http.StatusForbidden || rr.Body.String() != routeRefusalBody {
			t.Errorf("%s %s restricted: %d %s", route[0], route[1], rr.Code, rr.Body.String())
		}
		if rr := serveAs(server, "k-all", route[0], route[1], `{"model":"rc-allowed"}`); rr.Body.String() == routeRefusalBody {
			t.Errorf("%s %s unrestricted: refused", route[0], route[1])
		}
	}
	if rr := serveAs(server, "k-limited", http.MethodGet, "/muse-code/models", ""); rr.Body.String() == routeRefusalBody {
		t.Errorf("/muse-code/models must stay available: %d %s", rr.Code, rr.Body.String())
	}
}

func TestServerCodexAlphaSearchRequestCheck(t *testing.T) {
	server, _, _ := newRequestCheckServer(t)
	for _, path := range []string{"/v1/alpha/search", "/backend-api/codex/alpha/search"} {
		rr := serveAs(server, "k-limited", http.MethodPost, path, `{"model":"rc-hidden","query":"x"}`)
		want := `{"error":{"message":"unknown provider for model rc-hidden","type":"invalid_request_error","code":"model_not_found","param":"model"}}`
		if rr.Code != http.StatusBadRequest || rr.Body.String() != want {
			t.Errorf("%s disallowed model: %d %s", path, rr.Code, rr.Body.String())
		}
		wantAllowed := strings.ReplaceAll(want, "rc-hidden", "rc-allowed")
		for _, body := range []string{
			`{"model":"rc-allowed","query":"x","tools":[{"type":"image_generation","model":"rc-hidden"}]}`,
			`{"model":"rc-allowed","query":"x","models":["rc-allowed","rc-hidden"]}`,
			`{"model":"rc-allowed","query":"x","fallbacks":[{"model":"rc-hidden"}]}`,
			`{"model":"rc-allowed","query":"x","tools":[],"Tools":[{"model":"rc-hidden"}]}`,
		} {
			if rr := serveAs(server, "k-limited", http.MethodPost, path, body); rr.Code != http.StatusBadRequest || rr.Body.String() != wantAllowed {
				t.Errorf("%s %s: %d %s", path, body, rr.Code, rr.Body.String())
			}
		}
		for _, body := range []string{
			`{"query":"x"}`,
			`{"model":"","query":"x"}`,
			`{"model":"rc-allowed","model":"rc-hidden","query":"x"}`,
			`{"Model":"rc-allowed","query":"x"}`,
		} {
			if rr := serveAs(server, "k-limited", http.MethodPost, path, body); rr.Code != http.StatusForbidden || rr.Body.String() != routeRefusalBody {
				t.Errorf("%s %s: %d %s", path, body, rr.Code, rr.Body.String())
			}
		}
		for key, body := range map[string]string{
			"k-limited": `{"model":"rc-allowed(high)","query":"x"}`,
			"k-exact":   `{"model":"rc-allowed(high)","query":"x"}`,
			"k-all":     `{"Model":"rc-hidden","query":"x"}`,
		} {
			rr := serveAs(server, key, http.MethodPost, path, body)
			if rr.Body.String() == routeRefusalBody || strings.Contains(rr.Body.String(), "model_not_found") {
				t.Errorf("%s %s %s: refused %d %s", path, key, body, rr.Code, rr.Body.String())
			}
		}
	}
}

// Copilot /v1/decisions reaches the shared execute functions with the Copilot provider
// forced, so the request check applies to it even though it skips shared routing.
func TestServerCopilotDecisionsRequestCheck(t *testing.T) {
	server, exec, _ := newRequestCheckServer(t)
	const path = "/v1/decisions"
	decisions := func(model, extra string) string {
		return `{"model":"` + model + `","input":"hi","questions":[{"id":"q"}]` + extra + `}`
	}
	refusal := func(model string) string {
		return `{"error":{"message":"unknown provider for model ` + model + `","type":"invalid_request_error","code":"model_not_found","param":"model"}}`
	}

	for _, tc := range []struct{ key, body, want string }{
		{"k-limited", decisions("rc-hidden", ""), refusal("rc-hidden")},
		{"k-exact", decisions("rc-allowed-2", ""), refusal("rc-allowed-2")},
		{"k-limited", decisions("rc-allowed", `,"models":["rc-allowed","rc-hidden"]`), refusal("rc-allowed")},
		{"k-limited", decisions("rc-allowed", `,"fallbacks":[{"model":"rc-hidden"}]`), refusal("rc-allowed")},
	} {
		rr := serveAs(server, tc.key, http.MethodPost, path, tc.body)
		if rr.Code != http.StatusBadRequest || rr.Body.String() != tc.want {
			t.Errorf("%s %s: %d %s", tc.key, tc.body, rr.Code, rr.Body.String())
		}
	}

	// Allowed names, and every name for an unrestricted caller, pass the check and
	// reach Copilot account selection, which has no account here.
	for _, tc := range []struct{ key, model string }{
		{"k-limited", "rc-allowed"},
		{"k-exact", "rc-allowed"},
		{"k-all", "rc-hidden"},
	} {
		rr := serveAs(server, tc.key, http.MethodPost, path, decisions(tc.model, ""))
		if rr.Code != http.StatusNotFound || !strings.Contains(rr.Body.String(), "Copilot account") {
			t.Errorf("%s %s: want Copilot account selection's 404, got %d %s", tc.key, tc.model, rr.Code, rr.Body.String())
		}
	}
	if got := exec.calls.Load(); got != 0 {
		t.Fatalf("upstream calls = %d, want 0", got)
	}
}
