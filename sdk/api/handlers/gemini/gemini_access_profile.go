package gemini

import (
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/accessprofile"
)

// allowedModelDetail returns targetModel when the caller's access profile allows it,
// and nil otherwise, so a model outside the profile is answered as a missing one.
func (h *GeminiAPIHandler) allowedModelDetail(c *gin.Context, targetModel map[string]any) map[string]any {
	if name, _ := targetModel["name"].(string); targetModel != nil && !accessprofile.FromGin(c, h.CurrentConfig()).Allows(strings.TrimPrefix(name, "models/")) {
		return nil
	}
	return targetModel
}
