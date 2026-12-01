package api

import (
	"net/http"
	"strconv"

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

// refuseCodexAlphaSearch applies the request check to a Codex alpha search, which
// calls upstream directly, and reports whether it answered the request. A restricted
// caller that names no single model gets the route response, and a named model the
// profile does not allow gets the error shared routing returns for an unknown model.
func (s *Server) refuseCodexAlphaSearch(c *gin.Context, body []byte) bool {
	profile := accessprofile.FromGin(c, s.requestCheckConfig())
	if profile.Unrestricted() {
		return false
	}
	route := c.Request.Method + " " + c.Request.URL.Path
	model, ok := accessprofile.RequestModel(body)
	if !ok {
		accessprofile.LogRefusal(route, "", "no single model")
		accessprofile.WriteRouteRefusal(c)
		return true
	}
	checkName := handlers.AccessCheckName(model)
	if profile.Allows(checkName) {
		return false
	}
	accessprofile.LogRefusal(route, model, "model "+strconv.Quote(checkName))
	c.Data(http.StatusBadRequest, "application/json; charset=utf-8", []byte(handlers.UnknownModelError(model).Error.Error()))
	return true
}
