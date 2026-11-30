package accessprofile

import (
	"context"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// FromGin returns FromRequest for a handler that holds only the gin context. The
// request context carries the caller identity and the gin context carries the
// authentication metadata.
func FromGin(c *gin.Context, cfg *config.SDKConfig) Profile {
	ctx := context.Background()
	if c != nil && c.Request != nil {
		ctx = c.Request.Context()
	}
	if c != nil {
		ctx = context.WithValue(ctx, "gin", c)
	}
	return FromRequest(ctx, cfg)
}
