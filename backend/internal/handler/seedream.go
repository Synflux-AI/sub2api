package handler

import (
	"mime"
	"net/http"

	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// SeedreamImages exposes Ark's native synchronous image generation protocol
// (POST /api/v3/images/generations) through volcengine accounts.
func (h *OpenAIGatewayHandler) SeedreamImages(c *gin.Context) {
	if contentType := c.GetHeader("Content-Type"); contentType != "" {
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || mediaType != "application/json" {
			h.errorResponse(c, http.StatusUnsupportedMediaType, "invalid_request_error", "Seedream requires application/json")
			return
		}
	}
	key, ok := middleware.GetAPIKeyFromContext(c)
	if !ok || key.Group == nil || (key.Group.Platform != service.PlatformVolcengine && key.Group.Platform != service.PlatformComposite) {
		h.errorResponse(c, http.StatusForbidden, "permission_error", "Seedream requires a volcengine or composite group")
		return
	}
	setActualUpstreamEndpoint(c, EndpointSeedreamImages)
	h.handleGrokMedia(c, service.SeedreamEndpointImagesGenerations, "")
}
