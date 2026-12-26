package h2c

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func listen(t *testing.T, h http.HandlerFunc) (*Server, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	s := &Server{Server: &http.Server{Handler: h}}
	go func() {
		if err := s.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("Serve: %v", err)
		}
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		require.NoError(t, s.Shutdown(ctx))
	})
	return s, ln.Addr().String()
}

func client(t *testing.T) *http.Client {
	var p http.Protocols
	p.SetUnencryptedHTTP2(true)
	c := &http.Client{Transport: &http.Transport{Protocols: &p, ExpectContinueTimeout: time.Minute}, Timeout: 3 * time.Second}
	t.Cleanup(c.CloseIdleConnections)
	return c
}

func TestProtocols(t *testing.T) {
	_, addr := listen(t, func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil || r.RemoteAddr == "" {
			t.Errorf("request: %v, %q", err, r.RemoteAddr)
		}
		fmt.Fprintf(w, "%s %s %s %s %s %s", r.Proto, r.Host, r.Method, r.URL, r.Header.Get("X-Test"), b)
	})
	for proto, c := range map[string]*http.Client{"HTTP/1.1": {Timeout: 3 * time.Second}, "HTTP/2.0": client(t)} {
		req, err := http.NewRequest("POST", "http://"+addr+"/a?b=c", strings.NewReader("body"))
		require.NoError(t, err)
		req.Header.Set("X-Test", "ok")
		req.Header.Set("Expect", "100-continue") // holds the body back until the server agrees
		req.Host = "test.local"
		res, err := c.Do(req)
		require.NoError(t, err)
		b, err := io.ReadAll(res.Body)
		res.Body.Close()
		require.NoError(t, err)
		require.Equal(t, proto+" test.local POST /a?b=c ok body", string(b))
	}
}

func TestResponses(t *testing.T) {
	large := strings.Repeat("a", 1<<20)
	_, addr := listen(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "keep-alive")
		switch r.URL.Path {
		case "/204":
			w.WriteHeader(204)
		case "/304":
			w.WriteHeader(304)
		case "/large":
			io.WriteString(w, large)
			return
		case "/panic":
			panic("oops")
		case "/abort":
			panic(http.ErrAbortHandler)
		}
		io.WriteString(w, "test")
	})
	c := client(t)
	for _, path := range []string{"/panic", "/abort"} {
		_, err := c.Get("http://" + addr + path)
		require.ErrorContains(t, err, "INTERNAL_ERROR")
	}
	for _, tt := range []struct {
		method, path string
		code         int
		body, length string
	}{
		{"GET", "/", 200, "test", "4"},
		{"HEAD", "/", 200, "", "4"},
		{"GET", "/204", 204, "", ""},
		{"GET", "/304", 304, "", ""},
		{"GET", "/large", 200, large, ""},
	} {
		t.Run(tt.method+tt.path, func(t *testing.T) {
			req, err := http.NewRequest(tt.method, "http://"+addr+tt.path, nil)
			require.NoError(t, err)
			res, err := c.Do(req)
			require.NoError(t, err)
			defer res.Body.Close()
			b, err := io.ReadAll(res.Body)
			require.NoError(t, err)
			require.Equal(t, tt.body, string(b))
			require.Equal(t, tt.code, res.StatusCode)
			require.Equal(t, tt.length, res.Header.Get("Content-Length"))
			require.Empty(t, res.Header.Get("Connection"))
			_, err = http.ParseTime(res.Header.Get("Date"))
			require.NoError(t, err)
		})
	}
}

func TestParallelLargeResponses(t *testing.T) {
	large := strings.Repeat("a", 1<<20)
	_, addr := listen(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, large) })
	c := client(t)
	var wg sync.WaitGroup
	for range 30 {
		wg.Go(func() {
			res, err := c.Get("http://" + addr)
			if !assert.NoError(t, err) {
				return
			}
			defer res.Body.Close()
			n, err := io.Copy(io.Discard, res.Body)
			assert.NoError(t, err)
			assert.EqualValues(t, len(large), n)
		})
	}
	wg.Wait()
}

func TestStreamReset(t *testing.T) {
	done := make(chan struct{})
	_, addr := listen(t, func(w http.ResponseWriter, r *http.Request) {
		notify := w.(http.CloseNotifier).CloseNotify()
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		<-notify
		close(done)
	})
	res, err := client(t).Get("http://" + addr)
	require.NoError(t, err)
	res.Body.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("handler still waiting")
	}
}

func TestBodyLimit(t *testing.T) {
	_, addr := listen(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(w, r.Body)
	})
	c := client(t)
	for _, size := range []int{maxBody + 1, maxBody} {
		res, err := c.Post("http://"+addr, "text/plain", strings.NewReader(strings.Repeat("a", size)))
		require.NoError(t, err)
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		require.NoError(t, err)
		if size > maxBody {
			require.Equal(t, http.StatusRequestEntityTooLarge, res.StatusCode)
		} else {
			require.Equal(t, size, len(body))
		}
	}
}

// fullListener has no file descriptor left for the first connection.
type fullListener struct {
	net.Listener
	failed bool
}

func (l *fullListener) Accept() (net.Conn, error) {
	if !l.failed {
		l.failed = true
		return nil, &net.OpError{Op: "accept", Err: syscall.EMFILE}
	}
	return l.Listener.Accept()
}

func TestAcceptAfterTemporaryError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	s := &Server{Server: &http.Server{Handler: http.NotFoundHandler()}}
	go s.Serve(&fullListener{Listener: ln})
	defer s.Close()
	res, err := client(t).Get("http://" + ln.Addr().String())
	require.NoError(t, err)
	res.Body.Close()
}

func TestShutdownClosesUnusedConnections(t *testing.T) {
	s, addr := listen(t, func(http.ResponseWriter, *http.Request) {})
	unused, err := net.Dial("tcp", addr)
	require.NoError(t, err)
	defer unused.Close()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	require.NoError(t, s.Shutdown(ctx))
}
