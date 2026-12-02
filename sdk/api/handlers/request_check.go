package handlers

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/accessprofile"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/interfaces"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	"golang.org/x/net/context"
)

type noModelCallContextKey struct{}

type routedModelRecorderContextKey struct{}

// routedModelRecorder holds the routed name the request check compared for the turn
// that runs on its context. Each turn that opens a stream gets its own recorder.
type routedModelRecorder struct {
	mu   sync.Mutex
	name string
}

// WithoutModelCall marks a request that runs no model, such as retrieving a video job
// or its content, so the request check does not apply to it.
func WithoutModelCall(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, noModelCallContextKey{}, true)
}

// WithRoutedModelRecorder returns a context on which the execute functions record the
// routed name the request check compares, resolved "auto" included, for every caller.
// The returned function reads the last name recorded. A Responses WebSocket uses it to
// check later steering turns on the model of the turn that opened the stream.
func WithRoutedModelRecorder(ctx context.Context) (context.Context, func() string) {
	if ctx == nil {
		ctx = context.Background()
	}
	recorder := &routedModelRecorder{}
	read := func() string {
		recorder.mu.Lock()
		defer recorder.mu.Unlock()
		return recorder.name
	}
	return context.WithValue(ctx, routedModelRecorderContextKey{}, recorder), read
}

// checkRequestAccess applies the request check to a request about to be executed. The
// routed name is the normalized model routing returned, except where the server routes
// without resolving the requested name: a plugin executor, a model router's provider
// and a forced provider. A refusal is answered with the error routing returns for an
// unknown model named requestedModel.
func (h *BaseAPIHandler) checkRequestAccess(ctx context.Context, requestedModel, normalizedModel string, decision modelRouteDecision, execOptions modelExecutionOptions, body []byte) *interfaces.ErrorMessage {
	if ctx == nil {
		ctx = context.Background()
	}
	if skip, _ := ctx.Value(noModelCallContextKey{}).(bool); skip {
		return nil
	}
	recorder, _ := ctx.Value(routedModelRecorderContextKey{}).(*routedModelRecorder)
	profile := accessprofile.FromRequest(ctx, h.CurrentConfig())
	if recorder == nil && profile.Unrestricted() {
		return nil
	}
	routed := normalizedModel
	if decision.ExecutorPluginID != "" || decision.Provider != "" {
		routed = strings.TrimSpace(requestedModel)
	}
	checkName := AccessCheckName(routed)
	if recorder != nil {
		recorder.mu.Lock()
		recorder.name = checkName
		recorder.mu.Unlock()
	}
	reason, refused := profile.Refuses(checkName, body)
	if !refused {
		return nil
	}
	accessprofile.LogRefusal(requestCheckRoute(ctx, execOptions), requestedModel, reason)
	return UnknownModelError(requestedModel)
}

// checkRoutedRequestAccess applies the request check to a request routing accepted.
// It returns routeErr unchanged when routing already refused the request.
func (h *BaseAPIHandler) checkRoutedRequestAccess(ctx context.Context, routeErr *interfaces.ErrorMessage, requestedModel, normalizedModel string, decision modelRouteDecision, execOptions modelExecutionOptions, body []byte) *interfaces.ErrorMessage {
	if routeErr != nil {
		return routeErr
	}
	return h.checkRequestAccess(ctx, requestedModel, normalizedModel, decision, execOptions, body)
}

// checkStreamRequestAccess applies the request check to a streaming request routed to
// a plugin executor. It returns a closed channel holding the refusal, or nil when the
// request is allowed.
func (h *BaseAPIHandler) checkStreamRequestAccess(ctx context.Context, requestedModel string, decision modelRouteDecision, execOptions modelExecutionOptions, body []byte) <-chan *interfaces.ErrorMessage {
	errMsg := h.checkRequestAccess(ctx, requestedModel, "", decision, execOptions, body)
	if errMsg == nil {
		return nil
	}
	errChan := make(chan *interfaces.ErrorMessage, 1)
	errChan <- errMsg
	close(errChan)
	return errChan
}

// UnknownModelError is the error routing returns for a model it cannot route, built
// the same way: status 400 with the model name inserted through ojson. The access
// profile request check answers a refused model with it.
func UnknownModelError(modelName string) *interfaces.ErrorMessage {
	body := `{"error":{"message":"","type":"invalid_request_error","code":"model_not_found","param":"model"}}`
	body, errSet := ojson.Set(body, "error.message", "unknown provider for model "+modelName)
	if errSet != nil {
		body = `{"error":{"message":"unknown provider for model","type":"invalid_request_error","code":"model_not_found","param":"model"}}`
	}
	return &interfaces.ErrorMessage{
		StatusCode: http.StatusBadRequest,
		Error:      errors.New(body),
	}
}

// RefuseSteeringTurn applies the request check to a Responses WebSocket turn that does
// not pass through the execute functions. c is the connection's request, routedName is
// the name recorded for the turn that opened the stream, requestedModel is the name
// that turn requested, and payload is the turn's own payload. A refusal is answered
// with the error routing returns for an unknown model named requestedModel.
func RefuseSteeringTurn(c *gin.Context, profile accessprofile.Profile, routedName, requestedModel string, payload []byte) *interfaces.ErrorMessage {
	reason, refused := profile.Refuses(routedName, payload)
	if !refused {
		return nil
	}
	accessprofile.LogRefusal(accessprofile.RequestRoute(c), requestedModel, reason)
	return UnknownModelError(requestedModel)
}

// RefusesModel reports whether the request check refuses routedModel, and the other
// names and duplicate members of body when body is a JSON object, for the caller of c.
// A route that validates the model itself first, or that calls upstream without the
// execute functions, uses it to answer a refused request as it answers a model the
// server does not serve.
func (h *BaseAPIHandler) RefusesModel(c *gin.Context, routedModel string, body []byte) bool {
	profile := accessprofile.FromGin(c, h.CurrentConfig())
	reason, refused := profile.Refuses(AccessCheckName(routedModel), body)
	if refused {
		accessprofile.LogRefusal(accessprofile.RequestRoute(c), routedModel, reason)
	}
	return refused
}

// RestrictedCaller reports whether the caller of c has a restricted profile.
func (h *BaseAPIHandler) RestrictedCaller(c *gin.Context) bool {
	return !accessprofile.FromGin(c, h.CurrentConfig()).Unrestricted()
}

// AccessCheckName returns the name the request check compares for a routed name: the
// name without its thinking suffix, unless routing uses a model registered under the
// full suffixed name.
func AccessCheckName(routed string) string {
	routed = strings.TrimSpace(routed)
	parsed := thinking.ParseSuffix(routed)
	if !parsed.HasSuffix {
		return routed
	}
	base := strings.TrimSpace(parsed.ModelName)
	if base == routed {
		return routed
	}
	exact := util.GetProviderName(routed)
	if len(exact) > 0 && (len(util.GetProviderName(base)) == 0 || slices.Contains(exact, "copilot")) {
		return routed
	}
	return base
}

// requestCheckRoute names the route of a refused request for the refusal log: "plugin
// host" for a request from a plugin through the host model functions, else the HTTP
// route the request arrived on, else the path the request was executed for.
func requestCheckRoute(ctx context.Context, execOptions modelExecutionOptions) string {
	if execOptions.InternalSource {
		return strings.TrimSpace("plugin host " + execOptions.Path)
	}
	if c, ok := ctx.Value("gin").(*gin.Context); ok {
		if route := accessprofile.RequestRoute(c); route != "" {
			return route
		}
	}
	return execOptions.Path
}
