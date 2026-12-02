package openai

import (
	"context"
	"net/http"
	"strconv"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/accessprofile"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/interfaces"
	sdkaccess "github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

// writeRestrictedResponsesModels answers a restricted caller of the Responses model
// list with the catalog filtered by its access profile, and reports whether it
// answered. An unrestricted caller gets the unfiltered list from the handler.
func (h *OpenAIResponsesAPIHandler) writeRestrictedResponsesModels(c *gin.Context) bool {
	profile := accessprofile.FromGin(c, h.CurrentConfig())
	if profile.Unrestricted() {
		return false
	}
	body, errFilter := json.Marshal(gin.H{
		"object": "list",
		"data":   h.Models(),
	})
	if errFilter == nil {
		body, errFilter = accessprofile.FilterCatalog(profile, "openai", body)
	}
	if errFilter != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": gin.H{"message": "Invalid model catalog", "type": "api_error"}})
		return true
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", body)
	return true
}

// requestAccessProfile returns the access profile of the request on ctx, which limits
// the model list injected into Codex collaboration tools.
func requestAccessProfile(ctx context.Context, cfg *config.SDKConfig) accessprofile.Profile {
	return accessprofile.FromRequest(ctx, cfg)
}

// authenticateResponsesWebsocketTurn authenticates a Responses WebSocket turn and
// returns its principal, without the caller's access profile.
func (h *OpenAIResponsesAPIHandler) authenticateResponsesWebsocketTurn(c *gin.Context, baseReq *http.Request, payload []byte, requestModelName string, updateRequestContext bool) (string, *interfaces.ErrorMessage) {
	principal, _, errAuth := h.authenticateResponsesWebsocketTurnProfile(c, baseReq, payload, requestModelName, updateRequestContext)
	return principal, errAuth
}

// callerProfile returns the access profile of the connection's caller, for a turn
// that is not authenticated again. A nil handler has no config.
func (h *OpenAIResponsesAPIHandler) callerProfile(c *gin.Context) accessprofile.Profile {
	if h == nil {
		return accessprofile.FromGin(c, nil)
	}
	return accessprofile.FromGin(c, h.CurrentConfig())
}

// authenticatedProfile returns the access profile attached by a turn's successful
// authentication.
func (h *OpenAIResponsesAPIHandler) authenticatedProfile(result *sdkaccess.Result) accessprofile.Profile {
	return accessprofile.FromAuthentication(result.Provider, result.Principal, result.Metadata, h.CurrentConfig())
}

// refuseSteeringTurn applies the request check to a steering turn whose
// authentication succeeded. It returns errAuth unchanged when authentication failed.
func refuseSteeringTurn(errAuth *interfaces.ErrorMessage, c *gin.Context, profile accessprofile.Profile, routedName, requestedModel string, payload []byte) *interfaces.ErrorMessage {
	if errAuth != nil {
		return errAuth
	}
	return handlers.RefuseSteeringTurn(c, profile, routedName, requestedModel, payload)
}

// steerModelCheck refuses, for a restricted caller, a response.steer frame whose own
// "model" is not allowed by both the profile of the connection's authentication and
// the caller's profile in the current config. The executor checks a steering frame
// on the stream's model and then forwards the frame as sent, so a frame naming a
// model outside the profile must not reach it. A refused frame is answered by the
// input reader and never forwarded.
type steerModelCheck struct {
	// connection is the profile the connection was authenticated with at upgrade.
	connection accessprofile.Profile
	// current returns the caller's profile in the current config.
	current func() accessprofile.Profile
	route   string
}

// newSteerModelCheck returns the steering frame check for a connection, or nil when
// Codex response steering is off.
func (h *OpenAIResponsesAPIHandler) newSteerModelCheck(c *gin.Context, codexResponseSteering bool) *steerModelCheck {
	if !codexResponseSteering {
		return nil
	}
	connectionKey := usage.APIKeyFromContext(c.Request.Context())
	connectionProvider := usage.AccessProviderFromContext(c.Request.Context())
	return &steerModelCheck{
		connection: accessprofile.FromGin(c, h.CurrentConfig()),
		// With no metadata, the caller's profile resolves from the current config alone.
		current: func() accessprofile.Profile {
			return accessprofile.FromAuthentication(connectionProvider, connectionKey, nil, h.CurrentConfig())
		},
		route: accessprofile.RequestRoute(c),
	}
}

// refuse returns the unknown model error for a response.steer frame it refuses. It
// returns nil for every frame of an unrestricted caller without reading its model.
func (s *steerModelCheck) refuse(payload []byte) *interfaces.ErrorMessage {
	if s == nil || ojson.GetBytesNoCopy(payload, "type").String() != "response.steer" || !json.Valid(payload) {
		return nil
	}
	current := s.current()
	if s.connection.Unrestricted() && current.Unrestricted() {
		return nil
	}
	model := ojson.GetBytesNoCopy(payload, "model")
	if !model.Exists() {
		return nil
	}
	name := model.Raw
	if model.Type == ojson.String {
		name = model.String()
		checked := handlers.AccessCheckName(name)
		if s.connection.Allows(checked) && current.Allows(checked) {
			return nil
		}
	}
	accessprofile.LogRefusal(s.route, name, "steering frame model "+strconv.Quote(name))
	return handlers.UnknownModelError(name)
}
