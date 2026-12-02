package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/accessprofile"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
)

// requestCheckConfig returns the config snapshot the request check reads profiles from.
func (s *Server) requestCheckConfig() *config.SDKConfig {
	if s == nil || s.handlers == nil {
		return nil
	}
	return s.handlers.CurrentConfig()
}

// restrictedRouteGuard refuses a restricted caller on a route that calls a model in a
// way the request check cannot see. It must follow the route's authentication.
func (s *Server) restrictedRouteGuard() gin.HandlerFunc {
	return accessprofile.RefuseRestricted(s.requestCheckConfig)
}

// homeGeminiModelAllowed reports whether the caller's access profile allows the model
// of a home Gemini model entry. A model outside the profile is answered as a missing
// one.
func (s *Server) homeGeminiModelAllowed(c *gin.Context, entry homeModelEntry) bool {
	var sdkCfg *config.SDKConfig
	if cfg := s.getConfig(); cfg != nil {
		sdkCfg = &cfg.SDKConfig
	}
	return accessprofile.FromGin(c, sdkCfg).Allows(strings.TrimPrefix(strings.TrimSpace(entry.id), "models/"))
}

// refuseCodexAlphaSearch applies the request check to a Codex alpha search, which
// calls upstream directly, and reports whether it answered the request. A restricted
// caller that names no single model gets the route response, and a request the check
// refuses gets the error shared routing returns for an unknown model.
func (s *Server) refuseCodexAlphaSearch(c *gin.Context, body []byte) bool {
	if !s.handlers.RestrictedCaller(c) {
		return false
	}
	model, ok := accessprofile.RequestModel(body)
	if !ok {
		accessprofile.LogRefusal(accessprofile.RequestRoute(c), "", "no single model")
		accessprofile.WriteRouteRefusal(c)
		return true
	}
	if !s.handlers.RefusesModel(c, model, body) {
		return false
	}
	c.Data(http.StatusBadRequest, "application/json; charset=utf-8", []byte(handlers.UnknownModelError(model).Error.Error()))
	return true
}
