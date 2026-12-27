package middleware

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"pkg.jsn.cam/abacus/utils"
)

// Prometheus records how long each request took.
//
// Every new combination of labels adds about 22 series that are never freed, so
// a label must never hold anything a client chose. The route is the template
// ("/hit/:namespace/:key"), not the path.
func Prometheus() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()

		route := c.FullPath()
		switch route {
		case "/healthcheck": // Fly's checks aren't user traffic
			return
		case "/stream/:namespace/*key": // stays open for as long as the client likes
			return
		case "":
			route = "unmatched"
		}

		utils.HTTPRequestDuration.
			WithLabelValues(methodLabel(c.Request.Method), route, statusClass(c.Writer.Status())).
			Observe(time.Since(start).Seconds())
	}
}

// methodLabel returns the method if it is a standard one, or "other".
func methodLabel(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
		return method
	}

	return "other"
}

// statusClass turns 404 into "4xx".
func statusClass(code int) string {
	return strconv.Itoa(code/100) + "xx"
}
