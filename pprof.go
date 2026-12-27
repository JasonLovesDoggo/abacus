package main

import (
	"context"
	"net/http"
	"net/http/pprof"
	"runtime"
	"time"

	"pkg.jsn.cam/abacus/utils"
)

// startPprofServer serves profiles on a private port. Turn it on with
// PPROF_ENABLED=true and reach it with `fly proxy 6060 -a j-abacus`. It listens
// on all interfaces because `fly proxy` doesn't use loopback. It is still
// private, as fly.toml only makes 8080 public.
func startPprofServer(ctx context.Context) {
	if !envIs("PPROF_ENABLED", "true") {
		return
	}

	runtime.SetBlockProfileRate(int(time.Millisecond))
	runtime.SetMutexProfileFraction(100)
	utils.ServeUntil(ctx, "pprof", getEnv("PPROF_ADDR", ":6060"), pprofHandler())
}

func pprofHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)

	return mux
}
