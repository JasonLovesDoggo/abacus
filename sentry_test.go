package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// captureTransport records events instead of sending them to Sentry.
type captureTransport struct {
	mu     sync.Mutex
	events []*sentry.Event
}

func (t *captureTransport) Configure(sentry.ClientOptions)        {}
func (t *captureTransport) Flush(time.Duration) bool              { return true }
func (t *captureTransport) FlushWithContext(context.Context) bool { return true }
func (t *captureTransport) Close()                                {}
func (t *captureTransport) SendEvent(e *sentry.Event) {
	t.mu.Lock()
	t.events = append(t.events, e)
	t.mu.Unlock()
}
func (t *captureTransport) Events() []*sentry.Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]*sentry.Event(nil), t.events...)
}

func TestHandlerPanicIsReportedToSentry(t *testing.T) {
	tr := &captureTransport{}
	require.NoError(t, sentry.Init(sentry.ClientOptions{Dsn: "https://public@example.invalid/1", Transport: tr}))
	t.Cleanup(func() { sentry.CurrentHub().BindClient(nil) })

	router := setupTestRouter()
	router.GET("/test-panic", func(c *gin.Context) { panic("boom") })
	router.GET("/test-ok", func(c *gin.Context) { c.Status(http.StatusNoContent) })

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/test-ok", nil))
	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.Empty(t, tr.Events(), "a normal request must not send anything to Sentry")

	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/test-panic", nil))
	assert.Equal(t, http.StatusInternalServerError, w.Code, "gin.Recovery should still turn the panic into a 500")

	events := tr.Events()
	require.Len(t, events, 1, "the handler panic should be reported to Sentry exactly once")
	assert.Equal(t, "boom", events[0].Message)
	require.NotNil(t, events[0].Request, "the event should carry the request")
	assert.True(t, strings.HasSuffix(events[0].Request.URL, "/test-panic"), "request URL = %q", events[0].Request.URL)
}

// Startup must not wait for Sentry, and the startup message must still arrive.
func TestInitSentryDoesNotWaitForSentry(t *testing.T) {
	started := make(chan struct{})
	received := make(chan string, 1)
	ingest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		<-started // no answer until initSentry has returned
		received <- string(body)
	}))
	defer ingest.Close()

	t.Setenv("TESTING", "") // initSentry does nothing when this is true
	t.Setenv("SENTRY_ENABLED", "true")
	t.Setenv("SENTRY_DSN", strings.Replace(ingest.URL, "http://", "http://public@", 1)+"/1")
	t.Cleanup(func() { sentry.CurrentHub().BindClient(nil) })

	begin := time.Now()
	initSentry()

	took := time.Since(begin)
	close(started)
	assert.Less(t, took, 2*time.Second, "initSentry waited for Sentry to answer")

	select {
	case body := <-received:
		assert.Contains(t, body, "abacus startup: sentry wire OK")
	case <-time.After(10 * time.Second):
		t.Fatal("the startup message never reached Sentry")
	}
}
