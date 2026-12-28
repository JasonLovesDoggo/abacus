package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHandlerPanicReportsOneSentryEventAndReturns500(t *testing.T) {
	var events []*sentry.Event
	require.NoError(t, sentry.Init(sentry.ClientOptions{
		Dsn: "https://public@example.invalid/1",
		BeforeSend: func(e *sentry.Event, _ *sentry.EventHint) *sentry.Event {
			events = append(events, e)
			return nil
		},
	}))
	t.Cleanup(func() { sentry.CurrentHub().BindClient(nil) })

	router := setupTestRouter()
	router.GET("/panic", func(*gin.Context) { panic("boom") })

	a := serve(t, router)
	a.request("GET", "/healthcheck", 200)
	require.Empty(t, events)

	a.request("GET", "/panic", 500)
	require.Len(t, events, 1)
	require.Equal(t, "boom", events[0].Message)
	require.NotNil(t, events[0].Request)
	require.Equal(t, a.url+"/panic", events[0].Request.URL)
}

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
