package middleware

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"

	"github.com/getsentry/sentry-go"
	"github.com/gin-gonic/gin"
)

// SentryRecover reports a panic to Sentry, then re-panics so gin.Recovery
// still writes the 500. It must sit inside (after) gin.Recovery in the chain,
// or Recovery swallows the panic before it gets here.
//
// It replaces sentrygin, which on every request cloned a Sentry hub and built
// a transaction that was then dropped (tracing is off). This does nothing on a
// normal request; Sentry is only touched when something panics.
func SentryRecover() gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			err := recover()
			if err == nil {
				return
			}
			if !isBrokenPipe(err) {
				hub := sentry.CurrentHub().Clone()
				hub.Scope().SetRequest(c.Request)
				hub.RecoverWithContext(
					context.WithValue(c.Request.Context(), sentry.RequestContextKey, c.Request),
					err,
				)
			}
			panic(err)
		}()
		c.Next()
	}
}

// isBrokenPipe matches the client-disconnect errors sentrygin ignored: they
// are not bugs, and gin.Recovery handles them without a stack trace.
func isBrokenPipe(err any) bool {
	e, ok := err.(error)
	if !ok {
		return false
	}
	var opErr *net.OpError
	if !errors.As(e, &opErr) {
		return false
	}
	var sysErr *os.SyscallError
	if !errors.As(opErr.Err, &sysErr) {
		return false
	}
	msg := strings.ToLower(sysErr.Error())
	return strings.Contains(msg, "broken pipe") || strings.Contains(msg, "connection reset by peer")
}
