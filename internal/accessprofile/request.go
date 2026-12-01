package accessprofile

import (
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	log "github.com/sirupsen/logrus"
)

// routeRefusalBody is the body of the route response, which does not depend on the
// model requested.
const routeRefusalBody = `{"error":{"message":"this endpoint is not available for this API key","type":"permission_error","code":"access_profile_denied"}}`

// Top-level request members the check reads, or that lead to a member it reads.
var requestMembers = []string{"model", "agent", "models", "fallbacks", "tools", "input"}

// Members inside a fallback or tool entry, and inside an input entry.
var (
	modelMembers = []string{"model"}
	toolsMembers = []string{"tools"}
)

// Refuses reports whether the request check refuses a request whose routed name is
// routedName and whose body, as passed to execution, is body. The reason names what
// was refused, for the refusal log. An unrestricted profile never refuses, and a body
// that is not a JSON object is not read.
func (p Profile) Refuses(routedName string, body []byte) (reason string, refused bool) {
	if p.Unrestricted() {
		return "", false
	}
	if !p.Allows(routedName) {
		return "model " + strconv.Quote(routedName), true
	}
	return p.refusesBody(body)
}

// refusesBody applies the check to the other names a JSON request body selects and
// to the members that more than one reader could disagree on.
func (p Profile) refusesBody(body []byte) (string, bool) {
	root := ojson.ParseBytes(body)
	if !root.IsObject() {
		return "", false
	}
	if member := ambiguousMember(root, requestMembers); member != "" {
		return "ambiguous member " + strconv.Quote(member), true
	}
	if models := root.Get("models"); models.IsArray() {
		reason, refused := "", false
		models.ForEach(func(_, name ojson.Result) bool {
			if name.Type == ojson.String && !p.Allows(name.String()) {
				reason, refused = "model "+strconv.Quote(name.String()), true
			}
			return !refused
		})
		if refused {
			return reason, true
		}
	}
	if reason, refused := p.refusesEntryModels(root.Get("fallbacks")); refused {
		return reason, true
	}
	if reason, refused := p.refusesEntryModels(root.Get("tools")); refused {
		return reason, true
	}
	reason, refused := "", false
	if input := root.Get("input"); input.IsArray() {
		input.ForEach(func(_, entry ojson.Result) bool {
			if member := ambiguousMember(entry, toolsMembers); member != "" {
				reason, refused = "ambiguous member "+strconv.Quote(member), true
				return false
			}
			reason, refused = p.refusesEntryModels(entry.Get("tools"))
			return !refused
		})
	}
	return reason, refused
}

// refusesEntryModels checks the "model" of each entry of list, when list is an array.
func (p Profile) refusesEntryModels(list ojson.Result) (string, bool) {
	if !list.IsArray() {
		return "", false
	}
	reason, refused := "", false
	list.ForEach(func(_, entry ojson.Result) bool {
		if member := ambiguousMember(entry, modelMembers); member != "" {
			reason, refused = "ambiguous member "+strconv.Quote(member), true
			return false
		}
		if name := entry.Get("model"); name.Type == ojson.String && !p.Allows(name.String()) {
			reason, refused = "model "+strconv.Quote(name.String()), true
		}
		return !refused
	})
	return reason, refused
}

// RequestModel returns the top-level "model" a JSON request body names. ok is false
// when the body names no model, or holds "model" more than once or under a name that
// differs only by case, because readers would not agree on it.
func RequestModel(body []byte) (model string, ok bool) {
	root := ojson.ParseBytes(body)
	if !root.IsObject() || ambiguousMember(root, modelMembers) != "" {
		return "", false
	}
	value := root.Get("model")
	if value.Type != ojson.String {
		return "", false
	}
	model = strings.TrimSpace(value.String())
	return model, model != ""
}

// AmbiguousFormValue reports whether a multipart form holds field more than once,
// under a name that differs only by case, or as a file part. A file part counts even
// when it is the only one, because a server that writes field as a value would
// forward it beside the file part.
func AmbiguousFormValue(form *multipart.Form, field string) bool {
	if form == nil {
		return false
	}
	count := 0
	for name, values := range form.Value {
		if fold(name) != fold(field) {
			continue
		}
		if name != field {
			return true
		}
		count += len(values)
	}
	for name := range form.File {
		if fold(name) == fold(field) {
			return true
		}
	}
	return count > 1
}

// FromAuthentication returns the profile for an authentication result, by the rules
// FromRequest applies: the profile the built-in key check attached, else the profile
// of its key in cfg, and for another access provider the default profile of cfg.
func FromAuthentication(provider, principal string, metadata map[string]string, cfg *config.SDKConfig) Profile {
	if !isBuiltInCheck(provider) {
		return For(cfg).ForKey("")
	}
	if value, ok := metadata[MetadataKey]; ok {
		return decodeProfile(value)
	}
	return For(cfg).ForKey(principal)
}

// RefuseRestricted returns a gin middleware for a route that calls a model in a way
// the request check cannot see. It answers a caller whose profile is restricted with
// the route response, and passes every other caller on. It must run after
// authentication.
func RefuseRestricted(cfg func() *config.SDKConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		var snapshot *config.SDKConfig
		if cfg != nil {
			snapshot = cfg()
		}
		if FromGin(c, snapshot).Unrestricted() {
			c.Next()
			return
		}
		LogRefusal(RequestRoute(c), "", "")
		WriteRouteRefusal(c)
	}
}

// WriteRouteRefusal answers c with the route response and aborts it.
func WriteRouteRefusal(c *gin.Context) {
	c.Data(http.StatusForbidden, "application/json; charset=utf-8", []byte(routeRefusalBody))
	c.Abort()
}

// LogRefusal logs one refusal with the route, the model name the request named, and
// what was refused. It never logs the client API key.
func LogRefusal(route, requested, reason string) {
	fields := log.Fields{"route": route}
	if requested != "" {
		fields["requested"] = requested
	}
	if reason != "" {
		fields["refused"] = reason
	}
	log.WithFields(fields).Info("access profile: request refused")
}

// RequestRoute names the route of c for the refusal log: its method and path, or an
// empty string when c carries no request.
func RequestRoute(c *gin.Context) string {
	if c == nil || c.Request == nil || c.Request.URL == nil {
		return ""
	}
	return c.Request.Method + " " + c.Request.URL.Path
}

// decodeProfile decodes the patterns stored under MetadataKey. A value that does not
// decode yields a profile that allows no model.
func decodeProfile(value string) Profile {
	var patterns []string
	if errDecode := json.Unmarshal([]byte(value), &patterns); errDecode != nil {
		return Profile{}
	}
	return profileFromPatterns(patterns)
}
