package openai

import (
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/accessprofile"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
)

// refusesServedImagesModel reports whether the caller's profile refuses an image
// model that the route accepts only because the server serves it: a configured
// openai-compatibility image model, or an xAI image model behind a credential prefix.
// The route answers such a refused name with its own unsupported-model answer. Every
// other image model is accepted by name, so the request check in the execute
// functions answers it with the routing error instead.
func (h *OpenAIAPIHandler) refusesServedImagesModel(c *gin.Context, model string) bool {
	if isCodexImagesToolModel(model) {
		return false
	}
	prefix, baseModel := imagesModelParts(model)
	if isXAIImagesBaseModel(baseModel) && (strings.TrimSpace(prefix) == "" || isXAIVendorAlias(prefix)) {
		return false
	}
	return h.RefusesModel(c, h.imagesRoutedModel(model))
}

// refuseAmbiguousImagesModelField answers a restricted caller whose multipart image
// form holds "model" more than once, or under a name that differs only by case, with
// the routing error for the model the route would use, and reports whether it did.
func (h *OpenAIAPIHandler) refuseAmbiguousImagesModelField(c *gin.Context, form map[string][]string, model string) bool {
	if !accessprofile.AmbiguousFormValue(form, "model") || !h.RestrictedCaller(c) {
		return false
	}
	route := ""
	if c.Request != nil && c.Request.URL != nil {
		route = c.Request.Method + " " + c.Request.URL.Path
	}
	accessprofile.LogRefusal(route, model, `ambiguous member "model"`)
	h.WriteErrorResponse(c, handlers.UnknownModelError(h.imagesRoutedModel(model)))
	return true
}

// imagesRoutedModel returns the name the image route passes to routing for model.
func (h *OpenAIAPIHandler) imagesRoutedModel(model string) string {
	if !isCodexImagesToolModel(model) && isXAIImagesModel(model) {
		return h.routingXAIImagesModel(model)
	}
	return strings.TrimSpace(model)
}
