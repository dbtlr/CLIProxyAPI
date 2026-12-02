package musecode

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/accessprofile"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// writeModelCatalog writes the model list when no shared model list writer is set,
// filtered by the caller's access profile.
func (h *Handler) writeModelCatalog(c *gin.Context, body []byte) {
	var sdkCfg *config.SDKConfig
	if cfg := h.currentConfig(); cfg != nil {
		sdkCfg = &cfg.SDKConfig
	}
	body, errFilter := accessprofile.FilterCatalog(accessprofile.FromGin(c, sdkCfg), "openai", body)
	if errFilter != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "invalid model catalog"})
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", body)
}
