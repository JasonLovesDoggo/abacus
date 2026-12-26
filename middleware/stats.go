package middleware

import (
	"strings"

	"github.com/gin-gonic/gin"

	"pkg.jsn.cam/abacus/utils"
)

// Stats counts requests by the first part of their path, such as "hit".
func Stats() gin.HandlerFunc {
	return func(c *gin.Context) {
		action, _, _ := strings.Cut(strings.TrimPrefix(c.Request.URL.Path, "/"), "/")
		utils.StatsManager.RecordStat(action)
		c.Next()
	}
}
