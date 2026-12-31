package middleware

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	ratelimit "github.com/JGLTechnologies/gin-rate-limit"
	"github.com/gin-gonic/gin"
)

var rateLimitPolicy string

const window = 10 // seconds
const limit = 30

func keyFunc(c *gin.Context) string {
	return c.ClientIP()
	// return c.ClientIP() + c.FullPath()

}
func errorHandler(c *gin.Context, info ratelimit.Info) {
	wait := time.Until(info.ResetTime)

	// Whole seconds, rounded up.
	c.Header("Retry-After", strconv.Itoa(max(1, int(math.Ceil(wait.Seconds())))))
	c.Header("RateLimit-Reset", fmt.Sprintf("%d", info.ResetTime.Unix()))
	c.Header("RateLimit-Remaining", "0")
	c.Header("RateLimit-Policy", rateLimitPolicy)

	// Last, because headers set after the body are never sent.
	c.JSON(http.StatusTooManyRequests, gin.H{
		"error": "Too many requests. Try again in " + wait.String(),
	})
}
func beforeResponse(c *gin.Context, info ratelimit.Info) {
	c.Header("RateLimit-Remaining", fmt.Sprintf("%v", info.RemainingHits))
	c.Header("RateLimit-Reset", fmt.Sprintf("%d", info.ResetTime.Unix()))
	c.Header("RateLimit-Policy", rateLimitPolicy)
}

func RateLimit() gin.HandlerFunc {
	// Each IP can make 30 requests per 10 seconds, see memoryStore.
	rateLimitPolicy = strconv.Itoa(limit) + ";w=" + strconv.Itoa(window) // paragraph 2.1 of the IETF Draft
	mw := RateLimiter(newMemoryStore(), &ratelimit.Options{
		ErrorHandler:   errorHandler,
		KeyFunc:        keyFunc,
		BeforeResponse: beforeResponse,
	})
	return mw
}
func RateLimiter(s ratelimit.Store, options *ratelimit.Options) gin.HandlerFunc {
	if options == nil {
		options = &ratelimit.Options{}
	}
	return func(c *gin.Context) {
		key := options.KeyFunc(c)
		info := s.Limit(key, c)
		options.BeforeResponse(c, info)
		if c.IsAborted() {
			return
		}
		if info.RateLimited {
			options.ErrorHandler(c, info)
			c.Abort()
		} else {
			c.Next()
		}
	}
}
