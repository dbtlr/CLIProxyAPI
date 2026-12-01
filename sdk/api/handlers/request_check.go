package handlers

import (
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/accessprofile"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/interfaces"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	"golang.org/x/net/context"
)

type noModelCallContextKey struct{}

type routedModelRecorderContextKey struct{}

// routedModelRecorder holds the last routed name the request check compared.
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
	if decision.ExecutorPluginID != "" || decision.Provider != "" || strings.TrimSpace(execOptions.ForcedProvider) != "" {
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
	accessprofile.LogRefusal(requestCheckRoute(ctx, execOptions.Path), requestedModel, reason)
	return UnknownModelError(requestedModel)
}

// RefuseSteeringTurn applies the request check to a Responses WebSocket turn that does
// not pass through the execute functions. routedName is the name recorded for the turn
// that opened the stream, and payload is the turn's own payload. A refusal is answered
// with the error routing returns for an unknown model named requestedModel.
func RefuseSteeringTurn(profile accessprofile.Profile, routedName, requestedModel string, payload []byte) *interfaces.ErrorMessage {
	reason, refused := profile.Refuses(routedName, payload)
	if !refused {
		return nil
	}
	accessprofile.LogRefusal("responses websocket turn", requestedModel, reason)
	return UnknownModelError(requestedModel)
}

// RefusesModel reports whether the request check refuses routedModel for the caller of
// c. A route that validates the model itself first uses it to answer a refused name
// as it answers a model the server does not serve.
func (h *BaseAPIHandler) RefusesModel(c *gin.Context, routedModel string) bool {
	profile := accessprofile.FromGin(c, h.CurrentConfig())
	if profile.Unrestricted() {
		return false
	}
	checkName := AccessCheckName(routedModel)
	if profile.Allows(checkName) {
		return false
	}
	route := ""
	if c != nil && c.Request != nil && c.Request.URL != nil {
		route = c.Request.Method + " " + c.Request.URL.Path
	}
	accessprofile.LogRefusal(route, routedModel, "model "+strconv.Quote(checkName))
	return true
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

// requestCheckRoute names the route of a refused request for the refusal log.
func requestCheckRoute(ctx context.Context, path string) string {
	if c, ok := ctx.Value("gin").(*gin.Context); ok && c != nil && c.Request != nil && c.Request.URL != nil {
		return c.Request.Method + " " + c.Request.URL.Path
	}
	return path
}
