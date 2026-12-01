package handlers

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/accessprofile"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/constant"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/interfaces"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	sdkaccess "github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdkconfig "github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
)

const requestCheckProvider = "requestchecktest"

// requestCheckExecutor records every upstream call.
type requestCheckExecutor struct {
	calls  atomic.Int32
	models []string
}

func (e *requestCheckExecutor) Identifier() string { return requestCheckProvider }

func (e *requestCheckExecutor) record(req coreexecutor.Request) {
	e.calls.Add(1)
	e.models = append(e.models, req.Model)
}

func (e *requestCheckExecutor) Execute(_ context.Context, _ *coreauth.Auth, req coreexecutor.Request, _ coreexecutor.Options) (coreexecutor.Response, error) {
	e.record(req)
	return coreexecutor.Response{Payload: []byte(`{"ok":true}`)}, nil
}

func (e *requestCheckExecutor) ExecuteStream(_ context.Context, _ *coreauth.Auth, req coreexecutor.Request, _ coreexecutor.Options) (*coreexecutor.StreamResult, error) {
	e.record(req)
	chunks := make(chan coreexecutor.StreamChunk, 1)
	chunks <- coreexecutor.StreamChunk{Payload: []byte(`data: {"ok":true}`)}
	close(chunks)
	return &coreexecutor.StreamResult{Chunks: chunks}, nil
}

func (e *requestCheckExecutor) CountTokens(_ context.Context, _ *coreauth.Auth, req coreexecutor.Request, _ coreexecutor.Options) (coreexecutor.Response, error) {
	e.record(req)
	return coreexecutor.Response{Payload: []byte(`{"input_tokens":1}`)}, nil
}

func (e *requestCheckExecutor) Refresh(_ context.Context, auth *coreauth.Auth) (*coreauth.Auth, error) {
	return auth, nil
}

func (e *requestCheckExecutor) HttpRequest(context.Context, *coreauth.Auth, *http.Request) (*http.Response, error) {
	return nil, errors.New("not implemented")
}

// newRequestCheckHandler returns a handler whose auth manager serves models through a
// recording executor.
func newRequestCheckHandler(t *testing.T, cfg *sdkconfig.SDKConfig, models ...*registry.ModelInfo) (*BaseAPIHandler, *requestCheckExecutor) {
	t.Helper()
	manager := coreauth.NewManager(nil, nil, nil)
	exec := &requestCheckExecutor{}
	manager.RegisterExecutor(exec)
	authID := "request-check-" + t.Name()
	if _, errRegister := manager.Register(context.Background(), &coreauth.Auth{ID: authID, Provider: requestCheckProvider, Status: coreauth.StatusActive}); errRegister != nil {
		t.Fatalf("register auth: %v", errRegister)
	}
	registry.GetGlobalRegistry().RegisterClient(authID, requestCheckProvider, models)
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(authID) })
	return NewBaseAPIHandlers(cfg, manager), exec
}

func requestCheckConfig() *sdkconfig.SDKConfig {
	return &sdkconfig.SDKConfig{
		APIKeys: []string{"k-limited", "k-all"},
		AccessProfiles: map[string]config.AccessProfile{
			"limited": {APIKeys: []string{"k-limited"}, Models: []string{"rc-allowed*"}},
		},
	}
}

// callerContext returns the context of a request the built-in key check
// authenticated with key, attaching patterns when patterns is not nil.
func callerContext(key string, patterns *string) context.Context {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	c.Set("userApiKey", key)
	c.Set("accessProvider", sdkaccess.DefaultAccessProviderName)
	if patterns != nil {
		c.Set("accessMetadata", map[string]string{accessprofile.MetadataKey: *patterns})
	}
	return context.WithValue(context.Background(), "gin", c)
}

func limitedCaller() context.Context {
	patterns := `["rc-allowed*"]`
	return callerContext("k-limited", &patterns)
}

type executeMode string

const (
	modeExecute executeMode = "execute"
	modeStream  executeMode = "stream"
	modeCount   executeMode = "count"
)

var executeModes = []executeMode{modeExecute, modeStream, modeCount}

// runExecute runs one execute function and returns its error, draining a stream.
func runExecute(h *BaseAPIHandler, ctx context.Context, mode executeMode, model, body string) *interfaces.ErrorMessage {
	switch mode {
	case modeStream:
		data, _, errs := h.ExecuteStreamWithAuthManager(ctx, "openai", model, []byte(body), "")
		if data != nil {
			for range data {
			}
		}
		var last *interfaces.ErrorMessage
		for errMsg := range errs {
			if errMsg != nil {
				last = errMsg
			}
		}
		return last
	case modeCount:
		_, _, errMsg := h.ExecuteCountWithAuthManager(ctx, "openai", model, []byte(body), "")
		return errMsg
	default:
		_, _, errMsg := h.ExecuteWithAuthManager(ctx, "openai", model, []byte(body), "")
		return errMsg
	}
}

func errorText(errMsg *interfaces.ErrorMessage) string {
	if errMsg == nil || errMsg.Error == nil {
		return ""
	}
	return errMsg.Error.Error()
}

func expectUnknownModel(t *testing.T, label string, errMsg *interfaces.ErrorMessage, model string) {
	t.Helper()
	want := `{"error":{"message":"unknown provider for model ` + model + `","type":"invalid_request_error","code":"model_not_found","param":"model"}}`
	if errMsg == nil || errMsg.StatusCode != http.StatusBadRequest || errorText(errMsg) != want {
		t.Errorf("%s: error = %+v (%s), want 400 %s", label, errMsg, errorText(errMsg), want)
	}
}

func TestRequestCheckRefusesModelOutsideProfileBeforeExecution(t *testing.T) {
	handler, exec := newRequestCheckHandler(t, requestCheckConfig(), &registry.ModelInfo{ID: "rc-hidden"}, &registry.ModelInfo{ID: "rc-allowed"})
	for _, mode := range executeModes {
		errMsg := runExecute(handler, limitedCaller(), mode, "rc-hidden", `{"model":"rc-hidden"}`)
		expectUnknownModel(t, string(mode), errMsg, "rc-hidden")
		// The key without attached metadata is looked up in the snapshot.
		errMsg = runExecute(handler, callerContext("k-limited", nil), mode, "rc-hidden(high)", `{"model":"rc-hidden(high)"}`)
		expectUnknownModel(t, string(mode)+" looked up", errMsg, "rc-hidden(high)")
	}
	if got := exec.calls.Load(); got != 0 {
		t.Fatalf("upstream calls = %d, want 0", got)
	}
}

func TestRequestCheckRefusalMatchesUnknownModel(t *testing.T) {
	handler, _ := newRequestCheckHandler(t, requestCheckConfig(), &registry.ModelInfo{ID: "rc-hidden"})
	for _, mode := range executeModes {
		refused := runExecute(handler, limitedCaller(), mode, "rc-hidden", `{"model":"rc-hidden"}`)
		unknown := runExecute(handler, callerContext("k-all", nil), mode, "rc-no-such-model", `{"model":"rc-no-such-model"}`)
		if refused == nil || unknown == nil || refused.StatusCode != unknown.StatusCode ||
			errorText(refused) != strings.ReplaceAll(errorText(unknown), "rc-no-such-model", "rc-hidden") {
			t.Errorf("%s: refusal %+v (%s) differs from unknown model %+v (%s)", mode, refused, errorText(refused), unknown, errorText(unknown))
		}
	}
}

func TestRequestCheckServesAllowedModelWithAndWithoutSuffix(t *testing.T) {
	handler, exec := newRequestCheckHandler(t, requestCheckConfig(), &registry.ModelInfo{ID: "rc-allowed"})
	for _, mode := range executeModes {
		for _, model := range []string{"rc-allowed", "rc-allowed(high)"} {
			before := exec.calls.Load()
			if errMsg := runExecute(handler, limitedCaller(), mode, model, `{"model":"`+model+`"}`); errMsg != nil {
				t.Errorf("%s %s: unexpected error %+v (%s)", mode, model, errMsg, errorText(errMsg))
			}
			if exec.calls.Load() != before+1 {
				t.Errorf("%s %s: upstream was not called", mode, model)
			}
		}
	}
}

func TestRequestCheckUsesFullSuffixedNameWhenRegisteredUnderIt(t *testing.T) {
	cfg := requestCheckConfig()
	cfg.AccessProfiles["exact"] = config.AccessProfile{APIKeys: []string{"k-exact"}, Models: []string{"rc-exact(high)"}}
	cfg.APIKeys = append(cfg.APIKeys, "k-exact")
	handler, exec := newRequestCheckHandler(t, cfg, &registry.ModelInfo{ID: "rc-exact(high)"})

	if errMsg := runExecute(handler, callerContext("k-exact", nil), modeExecute, "rc-exact(high)", `{}`); errMsg != nil {
		t.Fatalf("full name allowed: %+v (%s)", errMsg, errorText(errMsg))
	}
	cfg.AccessProfiles["exact"] = config.AccessProfile{APIKeys: []string{"k-exact"}, Models: []string{"rc-exact"}}
	errMsg := runExecute(handler, callerContext("k-exact", nil), modeExecute, "rc-exact(high)", `{}`)
	expectUnknownModel(t, "only base allowed", errMsg, "rc-exact(high)")
	if got := exec.calls.Load(); got != 1 {
		t.Fatalf("upstream calls = %d, want 1", got)
	}
}

func TestRequestCheckAutoIsCheckedOnTheResolvedModel(t *testing.T) {
	newest := &registry.ModelInfo{ID: "rc-auto-newest", Created: math.MaxInt64}
	handler, exec := newRequestCheckHandler(t, requestCheckConfig(), newest)

	errMsg := runExecute(handler, limitedCaller(), modeExecute, "auto", `{"model":"auto"}`)
	expectUnknownModel(t, "auto outside profile", errMsg, "auto")
	if exec.calls.Load() != 0 {
		t.Fatal("auto resolved outside the profile reached upstream")
	}

	patterns := `["rc-auto-*"]`
	if errMsg := runExecute(handler, callerContext("k-limited", &patterns), modeExecute, "auto", `{"model":"auto"}`); errMsg != nil {
		t.Fatalf("auto inside profile: %+v (%s)", errMsg, errorText(errMsg))
	}
	if len(exec.models) != 1 || exec.models[0] != "rc-auto-newest" {
		t.Fatalf("upstream models = %q", exec.models)
	}
}

func TestRequestCheckSecondaryNamesAndDuplicates(t *testing.T) {
	handler, exec := newRequestCheckHandler(t, requestCheckConfig(), &registry.ModelInfo{ID: "rc-allowed"})
	for _, body := range []string{
		`{"model":"rc-allowed","fallbacks":[{"model":"rc-hidden"}]}`,
		`{"model":"rc-allowed","tools":[{"type":"image_generation","model":"rc-hidden"}]}`,
		`{"model":"rc-allowed","input":[{"tools":[{"model":"rc-hidden"}]}]}`,
		`{"model":"rc-allowed","models":["rc-allowed","rc-hidden"]}`,
		`{"model":"rc-allowed","model":"rc-hidden"}`,
		`{"model":"rc-allowed","Model":"rc-hidden"}`,
		`{"model":"rc-allowed","agent":"a","Agent":"b"}`,
		`{"model":"rc-allowed","tools":[{"model":"rc-allowed","MODEL":"rc-hidden"}]}`,
	} {
		for _, mode := range executeModes {
			expectUnknownModel(t, string(mode)+" "+body, runExecute(handler, limitedCaller(), mode, "rc-allowed", body), "rc-allowed")
		}
	}
	if got := exec.calls.Load(); got != 0 {
		t.Fatalf("upstream calls = %d, want 0", got)
	}
	// An unrestricted caller is not checked.
	for _, mode := range executeModes {
		if errMsg := runExecute(handler, callerContext("k-all", nil), mode, "rc-allowed", `{"model":"rc-allowed","Model":"x","tools":[{"model":"rc-hidden"}]}`); errMsg != nil {
			t.Errorf("%s unrestricted: %+v (%s)", mode, errMsg, errorText(errMsg))
		}
	}
}

func TestRequestCheckRefusesBeforePluginExecutor(t *testing.T) {
	host := &handlerDirectExecutorRouteHost{}
	host.hasRouters = true
	host.route = func(context.Context, pluginapi.ModelRouteRequest) (pluginapi.ModelRouteResponse, bool) {
		return pluginapi.ModelRouteResponse{Handled: true, TargetKind: pluginapi.ModelRouteTargetExecutor, Target: "plugin-exec"}, true
	}
	handler, _ := newRequestCheckHandler(t, requestCheckConfig())
	handler.SetModelRouterHost(host)
	for _, mode := range executeModes {
		expectUnknownModel(t, string(mode), runExecute(handler, limitedCaller(), mode, "rc-plugin-model", `{}`), "rc-plugin-model")
	}
	if host.lastPluginID != "" {
		t.Fatalf("plugin executor %q was invoked", host.lastPluginID)
	}
	for _, mode := range executeModes {
		if errMsg := runExecute(handler, limitedCaller(), mode, "rc-allowed-plugin", `{}`); errMsg != nil {
			t.Errorf("%s allowed: %+v (%s)", mode, errMsg, errorText(errMsg))
		}
	}
	if host.lastPluginID != "plugin-exec" {
		t.Fatal("allowed model did not reach the plugin executor")
	}
}

func TestRequestCheckRefusesPluginRoutedProvider(t *testing.T) {
	host := &handlerDirectExecutorRouteHost{}
	host.hasRouters = true
	host.route = func(context.Context, pluginapi.ModelRouteRequest) (pluginapi.ModelRouteResponse, bool) {
		return pluginapi.ModelRouteResponse{Handled: true, TargetKind: pluginapi.ModelRouteTargetProvider, Target: requestCheckProvider, TargetModel: "rc-allowed"}, true
	}
	handler, exec := newRequestCheckHandler(t, requestCheckConfig(), &registry.ModelInfo{ID: "rc-allowed"})
	handler.SetModelRouterHost(host)
	for _, mode := range executeModes {
		expectUnknownModel(t, string(mode), runExecute(handler, limitedCaller(), mode, "rc-hidden", `{}`), "rc-hidden")
	}
	if got := exec.calls.Load(); got != 0 {
		t.Fatalf("upstream calls = %d, want 0", got)
	}
}

func TestRequestCheckRefusesForcedProviderAgent(t *testing.T) {
	handler, exec := newRequestCheckHandler(t, requestCheckConfig())
	req := ProtocolExecutionRequest{
		EntryProtocol:  constant.Interactions,
		ExitProtocol:   constant.Interactions,
		ForcedProvider: requestCheckProvider,
		Model:          "deep-research-agent",
		Body:           []byte(`{"agent":"deep-research-agent"}`),
	}
	_, errMsg := handler.ExecuteProtocolWithAuthManager(limitedCaller(), req)
	expectUnknownModel(t, "non-streaming", errMsg, "deep-research-agent")
	req.Stream = true
	_, errMsg = handler.ExecuteProtocolStreamWithAuthManager(limitedCaller(), req)
	expectUnknownModel(t, "streaming", errMsg, "deep-research-agent")
	if got := exec.calls.Load(); got != 0 {
		t.Fatalf("upstream calls = %d, want 0", got)
	}
}

func TestRequestCheckPluginHostRequestWithoutKeyGetsDefaultProfile(t *testing.T) {
	cfg := requestCheckConfig()
	cfg.AccessProfiles["default"] = config.AccessProfile{Models: []string{"rc-allowed"}}
	handler, exec := newRequestCheckHandler(t, cfg, &registry.ModelInfo{ID: "rc-hidden"}, &registry.ModelInfo{ID: "rc-allowed"})
	_, errMsg := handler.ExecuteModel(context.Background(), ModelExecutionRequest{EntryProtocol: "openai", Model: "rc-hidden", Body: []byte(`{}`)})
	expectUnknownModel(t, "plugin host", errMsg, "rc-hidden")
	if _, errMsg = handler.ExecuteModel(context.Background(), ModelExecutionRequest{EntryProtocol: "openai", Model: "rc-allowed", Body: []byte(`{}`)}); errMsg != nil {
		t.Fatalf("allowed: %+v (%s)", errMsg, errorText(errMsg))
	}
	if got := exec.calls.Load(); got != 1 {
		t.Fatalf("upstream calls = %d, want 1", got)
	}
}

func TestRequestCheckSkipsRequestThatRunsNoModel(t *testing.T) {
	handler, exec := newRequestCheckHandler(t, requestCheckConfig(), &registry.ModelInfo{ID: "rc-hidden"})
	if errMsg := runExecute(handler, WithoutModelCall(limitedCaller()), modeExecute, "rc-hidden", `{}`); errMsg != nil {
		t.Fatalf("retrieval: %+v (%s)", errMsg, errorText(errMsg))
	}
	if exec.calls.Load() != 1 {
		t.Fatal("retrieval did not reach upstream")
	}
}

func TestRequestCheckRecordsRoutedName(t *testing.T) {
	newest := &registry.ModelInfo{ID: "rc-recorded-newest", Created: math.MaxInt64}
	handler, _ := newRequestCheckHandler(t, &sdkconfig.SDKConfig{}, newest)
	ctx, routed := WithRoutedModelRecorder(context.Background())
	if errMsg := runExecute(handler, ctx, modeStream, "auto(high)", `{}`); errMsg != nil {
		t.Fatalf("stream: %+v (%s)", errMsg, errorText(errMsg))
	}
	if got := routed(); got != "rc-recorded-newest" {
		t.Fatalf("routed name = %q, want the resolved model without its suffix", got)
	}
}

// steeringTurnContext returns the gin context of a Responses WebSocket that the
// built-in key check authenticated with key.
func steeringTurnContext(key string) *gin.Context {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	c.Request.Header.Set("Authorization", "Bearer "+key)
	c.Set("userApiKey", key)
	return c
}

func TestSteeringTurnCheck(t *testing.T) {
	c := steeringTurnContext("k")
	limited := accessprofile.FromAuthentication(sdkaccess.DefaultAccessProviderName, "k", map[string]string{accessprofile.MetadataKey: `["rc-allowed*"]`}, nil)
	for label, payload := range map[string]string{
		"no model":         `{"type":"response.append"}`,
		"stream model":     `{"type":"response.steer","model":"auto"}`,
		"own model":        `{"type":"response.steer","model":"rc-allowed-other"}`,
		"own model suffix": `{"type":"response.steer","model":"rc-allowed(high)"}`,
	} {
		if errMsg := RefuseSteeringTurn(c, limited, "rc-allowed", "auto", []byte(payload)); errMsg != nil {
			t.Fatalf("%s: allowed turn refused: %s", label, errorText(errMsg))
		}
	}
	expectUnknownModel(t, "routed name removed", RefuseSteeringTurn(c, limited, "rc-hidden", "auto", []byte(`{}`)), "auto")
	expectUnknownModel(t, "tool model", RefuseSteeringTurn(c, limited, "rc-allowed", "rc-allowed", []byte(`{"tools":[{"model":"rc-hidden"}]}`)), "rc-allowed")
	expectUnknownModel(t, "duplicate model", RefuseSteeringTurn(c, limited, "rc-allowed", "rc-allowed", []byte(`{"model":"rc-allowed","model":"rc-hidden"}`)), "rc-allowed")
	expectUnknownModel(t, "own hidden model", RefuseSteeringTurn(c, limited, "rc-allowed", "auto", []byte(`{"type":"response.steer","model":"rc-hidden"}`)), "auto")
	unrestricted := accessprofile.For(nil).ForKey("")
	for _, payload := range []string{`{"Model":"y"}`, `{"model":"rc-hidden"}`} {
		if errMsg := RefuseSteeringTurn(c, unrestricted, "", "x", []byte(payload)); errMsg != nil {
			t.Fatalf("unrestricted turn %s refused: %s", payload, errorText(errMsg))
		}
	}
}

// captureRefusalLog records the entries the standard logger writes during a test.
func captureRefusalLog(t *testing.T) *logtest.Hook {
	t.Helper()
	oldLevel := log.GetLevel()
	log.SetLevel(log.InfoLevel)
	hook := logtest.NewLocal(log.StandardLogger())
	t.Cleanup(func() {
		log.SetLevel(oldLevel)
		log.StandardLogger().ReplaceHooks(make(log.LevelHooks))
	})
	return hook
}

func TestRequestCheckRefusalLogNamesRouteAndCause(t *testing.T) {
	const key = "sk-refusal-log-secret"
	cfg := requestCheckConfig()
	cfg.APIKeys = append(cfg.APIKeys, key)
	cfg.AccessProfiles["default"] = config.AccessProfile{APIKeys: []string{key}, Models: []string{"rc-allowed*"}}
	handler, _ := newRequestCheckHandler(t, cfg, &registry.ModelInfo{ID: "rc-hidden"})
	hook := captureRefusalLog(t)

	limited := accessprofile.FromAuthentication(sdkaccess.DefaultAccessProviderName, key, nil, cfg)
	_ = RefuseSteeringTurn(steeringTurnContext(key), limited, "rc-allowed", "rc-allowed", []byte(`{"type":"response.steer","tools":[{"model":"rc-hidden"}]}`))
	_ = RefuseSteeringTurn(steeringTurnContext(key), limited, "rc-allowed", "rc-allowed", []byte(`{"type":"response.steer","model":"rc-hidden-own"}`))
	_, _ = handler.ExecuteModel(context.Background(), ModelExecutionRequest{EntryProtocol: "openai", Model: "rc-hidden", Body: []byte(`{}`)})

	want := []struct{ route, requested, cause string }{
		{"GET /v1/responses", "rc-allowed", `"rc-hidden"`},
		{"GET /v1/responses", "rc-hidden-own", `"rc-hidden-own"`},
		{"plugin host", "rc-hidden", `"rc-hidden"`},
	}
	var refusals []*log.Entry
	for _, entry := range hook.AllEntries() {
		if entry.Message == "access profile: request refused" {
			refusals = append(refusals, entry)
		}
		if line, errLine := entry.String(); errLine != nil || strings.Contains(line, key) {
			t.Errorf("log entry leaks the client API key: %s", line)
		}
	}
	if len(refusals) != len(want) {
		t.Fatalf("refusal entries = %d, want %d", len(refusals), len(want))
	}
	for i, entry := range refusals {
		if entry.Data["route"] != want[i].route || entry.Data["requested"] != want[i].requested ||
			!strings.Contains(entry.Data["refused"].(string), want[i].cause) {
			t.Errorf("refusal %d fields = %v, want route %q, requested %q, refused naming %s", i, entry.Data, want[i].route, want[i].requested, want[i].cause)
		}
	}
}

func TestRequestCheckUsesFullSuffixedNameRegisteredUnderCopilot(t *testing.T) {
	cfg := requestCheckConfig()
	cfg.AccessProfiles["exact"] = config.AccessProfile{APIKeys: []string{"k-exact"}, Models: []string{"rc-cp"}}
	cfg.APIKeys = append(cfg.APIKeys, "k-exact")
	handler, exec := newRequestCheckHandler(t, cfg, &registry.ModelInfo{ID: "rc-cp"})
	copilotClient := "request-check-copilot-" + t.Name()
	registry.GetGlobalRegistry().RegisterClient(copilotClient, "copilot", []*registry.ModelInfo{{ID: "rc-cp(high)"}})
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(copilotClient) })

	errMsg := runExecute(handler, callerContext("k-exact", nil), modeExecute, "rc-cp(high)", `{}`)
	expectUnknownModel(t, "copilot suffixed name", errMsg, "rc-cp(high)")
	if got := exec.calls.Load(); got != 0 {
		t.Fatalf("upstream calls = %d, want 0", got)
	}
}
