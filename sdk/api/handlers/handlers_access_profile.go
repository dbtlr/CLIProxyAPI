package handlers

import (
	"bytes"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/accessprofile"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// filterModelList applies the caller's access profile to the final model catalog,
// after plugins, and returns the filtered body. When the catalog cannot be filtered it
// answers c with an error and returns false.
func (h *BaseAPIHandler) filterModelList(c *gin.Context, lifecycle *requestLifecycleTracker, sourceFormat string, body []byte) ([]byte, bool) {
	filtered, errFilter := accessprofile.FilterCatalog(accessprofile.FromGin(c, h.CurrentConfig()), sourceFormat, body)
	if errFilter != nil {
		c.Writer.Header().Del("Content-Length")
		lifecycle.complete(pluginapi.RequestCompletionFailed, http.StatusBadGateway, errFilter)
		c.JSON(http.StatusBadGateway, gin.H{"error": gin.H{"message": "Invalid model catalog", "type": "api_error"}})
		return nil, false
	}
	if !bytes.Equal(filtered, body) {
		c.Writer.Header().Del("Content-Length")
	}
	return filtered, true
}
