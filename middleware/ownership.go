package middleware

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"pkg.jsn.cam/abacus/utils"
)

// Auth lets a request through if it has the admin token of its counter.
func Auth(client *redis.Client) gin.HandlerFunc {
	return func(c *gin.Context) {
		if authorized(c, client) {
			c.Next()
		} else {
			c.Abort()
		}
	}
}

// authorized answers the request itself if it returns false.
func authorized(c *gin.Context, client *redis.Client) bool {
	token, ok := strings.CutPrefix(c.GetHeader("Authorization"), "Bearer ")
	if !ok {
		token = c.Query("token")
		if token == "" {
			utils.Fail(c, http.StatusBadRequest,
				"Token is required, please provide a token in the format of a Bearer token header or ?token=ADMIN_TOKEN")
			return false
		}
	}

	counterKey := utils.UncheckedCounterKey(c)
	if counterKey == "" {
		if !c.Writer.Written() { // an empty name, which UncheckedCounterKey doesn't answer
			c.Status(http.StatusBadRequest)
		}

		return false
	}

	want, err := client.Get(context.Background(), utils.AdminKey(counterKey)).Result()
	switch {
	case errors.Is(err, redis.Nil):
		utils.Fail(c, http.StatusBadRequest,
			"This entry is genuine and does not have an admin key. You cannot delete it. If you wanted to delete it, you should have created it with the /create endpoint.")
	case err != nil:
		utils.Fail(c, http.StatusInternalServerError, "Failed to verify token. Try again later.")
	case token != want:
		utils.Fail(c, http.StatusUnauthorized, "token is invalid")
	default:
		return true
	}

	return false
}
