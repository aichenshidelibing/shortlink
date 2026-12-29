package middleware

import (
	"net/http"
	"shortlink/internal/model"
	"shortlink/internal/service"
	"strings"

	"github.com/gin-gonic/gin"
)

func RequireAPIKeyPermission(keySvc *service.APIKeyService, permission string) gin.HandlerFunc {
	return RequireAPIKeyPermissionWithCost(keySvc, 1, permission)
}

func RequireAPIKeyReadPermission(keySvc *service.APIKeyService, permissions ...string) gin.HandlerFunc {
	return RequireAPIKeyPermissionWithCost(keySvc, 0, permissions...)
}

func RequireAPIKeyPermissionWithCost(keySvc *service.APIKeyService, quotaCost int, permissions ...string) gin.HandlerFunc {
	return func(c *gin.Context) {
		v, ok := c.Get("api_key")
		if !ok {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "api key required"})
			return
		}
		key, ok := v.(*model.APIKey)
		if !ok {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "api key permission denied"})
			return
		}
		allowed := len(permissions) == 0
		for _, perm := range permissions {
			if keySvc.HasPermission(key, perm) {
				allowed = true
				break
			}
		}
		if !allowed {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "api key permission denied"})
			return
		}
		if quotaCost > 0 {
			if err := keySvc.CheckQuota(c.Request.Context(), key, quotaCost); err != nil {
				c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": err.Error()})
				return
			}
		}
		c.Next()
	}
}

func extractAPIKeyHeader(c *gin.Context) string {
	if key := strings.TrimSpace(c.GetHeader("X-API-Key")); key != "" {
		return key
	}
	authz := strings.TrimSpace(c.GetHeader("Authorization"))
	if len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
		return strings.TrimSpace(authz[7:])
	}
	return ""
}

func APIKeyAuth(keySvc *service.APIKeyService) gin.HandlerFunc {
	return func(c *gin.Context) {
		key := extractAPIKeyHeader(c)
		if key == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "api key required"})
			return
		}

		apiKey, err := keySvc.Validate(c.Request.Context(), key)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid api key"})
			return
		}

		c.Set("api_key_id", apiKey.ID)
		c.Set("api_key", apiKey)
		c.Next()
	}
}
