package main

import (
	"context"
	"errors"
	"log"
	"math"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/anandvarma/namegen"
	"github.com/getsentry/sentry-go"
	"github.com/gin-gonic/gin"

	"pkg.jsn.cam/abacus/utils"
)

const (
	DocsUrl = "https://jasoncameron.dev/abacus/"
	Version = "1.6.0"
)

var (
	StartTime time.Time
	Shard     = namegen.New().Get()
)

// Counters are kept in an int, so this doesn't compile on 32-bit systems.
var _ int = math.MaxInt64

func getEnv(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

func envIs(key, value string) bool {
	return strings.EqualFold(os.Getenv(key), value)
}

func init() {
	utils.LoadEnv()
	gin.SetMode(gin.ReleaseMode)
	if envIs("DEBUG", "true") {
		gin.SetMode(gin.DebugMode)
	}
	connectRedis()
}

// initSentry turns on error reports. Timings are in Prometheus instead.
func initSentry() {
	if envIs("SENTRY_ENABLED", "false") || os.Getenv("TESTING") == "true" {
		return
	}
	err := sentry.Init(sentry.ClientOptions{
		Dsn:         getEnv("SENTRY_DSN", "https://76e82ebd5a8b301511aa8a518f1baf36@o4505315141025792.ingest.us.sentry.io/4511403097194496"),
		Release:     "abacus@" + Version,
		Environment: getEnv("SENTRY_ENV", "production"),
		Debug:       envIs("SENTRY_DEBUG", "true"),
	})
	if err != nil {
		log.Printf("Sentry initialization failed: %v", err)
		return
	}

	// If this never shows up in Sentry, the DSN or the network is broken. Don't
	// Flush here: that holds up listening for as long as Sentry takes to answer.
	sentry.WithScope(func(scope *sentry.Scope) {
		scope.SetTag("smoke_test", "startup")
		scope.SetLevel(sentry.LevelInfo)
		sentry.CaptureMessage("abacus startup: sentry wire OK (release=" + Version + ")")
	})
}

func initGetCache() {
	ttl, err := time.ParseDuration(getEnv("GET_CACHE_TTL", "250ms"))
	if err != nil {
		log.Fatalf("GET_CACHE_TTL: %v", err)
	}
	maxEntries, err := strconv.Atoi(getEnv("GET_CACHE_MAX_ENTRIES", "100000"))
	if err != nil {
		log.Fatalf("GET_CACHE_MAX_ENTRIES: %v", err)
	}
	utils.InitGetCache(ttl, maxEntries)
}

func main() {
	StartTime = time.Now()

	initSentry()
	defer sentry.Flush(2 * time.Second)

	stopping, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	Client.AddHook(utils.RedisTimingHook{Pool: "main"})
	initGetCache()
	utils.InitPrometheus(stopping, getEnv("METRICS_ADDR", ":9091"), Client)
	startPprofServer(stopping)

	// Fly's proxy sends requests over a few long-lived HTTP/2 connections (h2c,
	// see h2_backend in fly.toml). Its health checks use HTTP/1.1.
	var protocols http.Protocols
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	srv := &http.Server{
		Addr:      ":" + getEnv("PORT", "8080"),
		Handler:   CreateRouter(),
		Protocols: &protocols,
		// An open event stream counts too, so leave plenty of room.
		HTTP2: &http.HTTP2Config{MaxConcurrentStreams: 1000},
	}
	// Shutdown waits for requests in progress, and streams never finish on
	// their own.
	srv.RegisterOnShutdown(utils.ValueEventServer.CloseAll)

	go func() {
		log.Println("Listening on " + srv.Addr)
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("listen: %s\n", err)
		}
	}()

	<-stopping.Done()
	log.Println("Shutdown signal received")

	// Fly kills the process 5 seconds after SIGTERM, so leave time to save the
	// stats.
	deadline, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := srv.Shutdown(deadline); err != nil {
		log.Printf("Some requests did not finish in time: %v", err)
	}
	utils.StatsManager.Save()
	if err := Client.Close(); err != nil {
		log.Printf("Error closing Redis client: %v", err)
	}
	log.Println("Server exiting")
}
