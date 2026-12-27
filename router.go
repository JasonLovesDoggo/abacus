package main

import (
	"log"
	"net/http"
	"os"
	"time"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"

	"pkg.jsn.cam/abacus/middleware"
	"pkg.jsn.cam/abacus/utils"
)

func CreateRouter() *gin.Engine {
	utils.InitializeStatsManager(Client)
	batcher = utils.NewBatcher(Client)

	// Requests don't wait for their line in the access log to be written.
	gin.DefaultWriter = utils.DefaultAsyncStdout()
	gin.DefaultErrorWriter = gin.DefaultWriter

	r := gin.New()

	// Without this, the client IP is the first X-Forwarded-For entry, which
	// clients can set to anything. That picks their rate limit bucket.
	r.TrustedPlatform = os.Getenv("CLIENT_IP_HEADER")

	r.Use(gin.Logger())
	r.Use(gin.Recovery())
	r.Use(cors.New(cors.Config{
		AllowAllOrigins: true,
		AllowMethods:    []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"},
		AllowHeaders:    []string{"Origin", "Content-Length", "Content-Type", "Authorization"},
		MaxAge:          12 * time.Hour,
	}))
	r.Use(middleware.SentryRecover()) // after Recovery, or it never sees a panic
	r.Use(middleware.Prometheus())    // before the rest, to time all of it

	r.NoRoute(redirectToDocs)
	r.StaticFile("/favicon.svg", "./assets/favicon.svg")
	r.StaticFile("/favicon.ico", "./assets/favicon.ico")

	if gin.IsDebugging() {
		r.GET("/debug/pprof/*profile", gin.WrapH(pprofHandler()))
	}

	public := r.Group("", middleware.Stats())

	if os.Getenv("RATE_LIMIT_ENABLED") == "true" {
		public.Use(middleware.RateLimit())
		log.Println("Rate limiting enabled")
	}

	public.GET("/healthcheck", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok", "uptime": time.Since(StartTime).String()})
	})

	public.GET("/docs", redirectToDocs)
	public.GET("/stats", StatsView)

	public.GET("/hit/:namespace/:key", HitView)
	public.GET("/hit/:namespace/:key/shield", HitShieldView)
	public.GET("/get/:namespace/:key", GetView)
	public.GET("/get/:namespace/:key/shield", GetShieldView)
	public.GET("/stream/:namespace/*key", StreamValueView)
	public.GET("/info/:namespace/*key", InfoView)
	public.GET("/create/:namespace/*key", CreateView)
	public.POST("/create/:namespace/*key", CreateView)
	public.GET("/create/", CreateRandomView)
	public.POST("/create/", CreateRandomView)

	owner := public.Group("", middleware.Auth(Client))
	owner.POST("/delete/:namespace/*key", DeleteView)
	owner.POST("/set/:namespace/*key", SetView)
	owner.POST("/reset/:namespace/*key", ResetView)
	owner.POST("/update/:namespace/*key", UpdateByView)

	return r
}

func redirectToDocs(c *gin.Context) {
	c.Redirect(http.StatusPermanentRedirect, DocsUrl)
}
