package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"pkg.jsn.cam/abacus/utils"
)

var metricsURL string

func TestMain(m *testing.M) {
	if os.Getenv("TESTING") != "true" {
		log.Fatal("Set TESTING=true to run tests with miniredis")
	}

	ctx := context.Background()
	if size, err := Client.DBSize(ctx).Result(); err != nil || size != 0 {
		log.Fatal("Tests need an empty miniredis database")
	}

	addr := freeAddress()
	utils.InitPrometheus(ctx, addr, Client)
	metricsURL = "http://" + addr + "/metrics"
	os.Exit(m.Run())
}

type api struct {
	t       *testing.T
	url     string
	client  *http.Client
	headers http.Header
}

func setupTestRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	return CreateRouter()
}

func newAPI(t *testing.T) api {
	t.Helper()

	// Repeated runs share the miniredis and read cache created at startup.
	require.NoError(t, Client.FlushDB(t.Context()).Err())
	utils.InitGetCache(250*time.Millisecond, 100_000)

	return serve(t, setupTestRouter())
}

func serve(t *testing.T, router http.Handler) api {
	server := httptest.NewUnstartedServer(router)
	server.Config.Protocols = new(http.Protocols)
	server.Config.Protocols.SetHTTP1(true)
	server.Config.Protocols.SetUnencryptedHTTP2(true) // like the real server

	server.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		conn.(*net.TCPConn).SetWriteBuffer(64 << 10) // so that tests can fill it
		return ctx
	}

	server.Start()
	t.Cleanup(server.Close)

	return connect(t, server.URL)
}

func connect(t *testing.T, url string) api {
	client := &http.Client{
		Timeout: 30 * time.Second, // covers a whole stream
		// Reusing connections can leave a spare one open, and the server waits for
		// its first request while shutting down.
		Transport:     &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return api{t, url, client, make(http.Header)}
}

type reply struct {
	*http.Response
	body string
}

func (a api) request(method, path string, status int) reply {
	a.t.Helper()

	req, err := http.NewRequest(method, a.url+path, nil)
	require.NoError(a.t, err)
	req.Header = a.headers.Clone()

	resp, err := a.client.Do(req)
	require.NoError(a.t, err)
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	require.NoError(a.t, err)
	require.Equal(a.t, status, resp.StatusCode, "%s %s: %s", method, path, body)

	return reply{resp, string(body)}
}

func (a api) json(method, path string, status int, want string) {
	a.t.Helper()
	require.JSONEq(a.t, want, a.request(method, path, status).body, path)
}

type counter struct {
	Namespace, Key string
	Value          *int
	Token          string `json:"admin_key"`
}

func (a api) create(path string) counter {
	a.t.Helper()

	resp := a.request("POST", "/create/"+path, 201)
	var c counter
	require.NoError(a.t, json.Unmarshal([]byte(resp.body), &c))
	require.NotNil(a.t, c.Value)
	require.NotEmpty(a.t, c.Token)

	return c
}

func expectSubscribers(t *testing.T, n int) {
	t.Helper()
	want := fmt.Sprintf("abacus_sse_clients_total %d\n", n)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		resp, err := http.Get(metricsURL)
		require.NoError(c, err)
		defer resp.Body.Close()

		body, err := io.ReadAll(resp.Body)
		require.NoError(c, err)
		require.Contains(c, string(body), want)
	}, 2*time.Second, 5*time.Millisecond)
}

type stream struct {
	*bufio.Reader
	io.Closer
}

func (a api) stream(path string) stream {
	a.t.Helper()

	resp, err := a.client.Get(a.url + "/stream/" + path)
	require.NoError(a.t, err)
	a.t.Cleanup(func() { resp.Body.Close() })
	require.Equal(a.t, 200, resp.StatusCode)
	require.Equal(a.t, "text/event-stream", resp.Header.Get("Content-Type"))

	return stream{bufio.NewReader(resp.Body), resp.Body}
}

func (s stream) expect(t *testing.T, value int) {
	t.Helper()

	line, err := s.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, fmt.Sprintf("data: {\"value\":%d}\n", value), line)

	blank, err := s.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "\n", blank)
}

func freeAddress() string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	defer ln.Close()

	return ln.Addr().String()
}

func startServer(t *testing.T, db *miniredis.Miniredis) (api, *exec.Cmd) {
	t.Helper()

	bin := filepath.Join(t.TempDir(), "abacus")
	out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput()
	require.NoError(t, err, string(out))

	addr := freeAddress()
	_, port, err := net.SplitHostPort(addr)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)

	cmd := exec.CommandContext(ctx, bin)
	cmd.Env = append(os.Environ(), "PORT="+port, "METRICS_ADDR=127.0.0.1:0",
		"TESTING=false", "SENTRY_ENABLED=false", "PPROF_ENABLED=false", "RATE_LIMIT_ENABLED=false",
		"REDIS_HOST="+db.Host(), "REDIS_PORT="+db.Port(), "REDIS_DB=0")
	cmd.Stderr = os.Stderr
	require.NoError(t, cmd.Start())

	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			cmd.Wait()
		}
	})

	require.Eventually(t, func() bool {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		return err == nil && conn.Close() == nil
	}, 5*time.Second, 10*time.Millisecond)

	return connect(t, "http://"+addr), cmd
}
