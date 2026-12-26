package h2c

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

func raw(t *testing.T, addr string, settings ...http2.Setting) *http2.Framer {
	t.Helper()
	nc, err := net.Dial("tcp", addr)
	require.NoError(t, err)
	t.Cleanup(func() { nc.Close() })
	require.NoError(t, nc.SetDeadline(time.Now().Add(3*time.Second)))
	_, err = io.WriteString(nc, http2.ClientPreface)
	require.NoError(t, err)
	f := http2.NewFramer(nc, nc)
	f.ReadMetaHeaders = hpack.NewDecoder(4096, nil)
	require.NoError(t, f.WriteSettings(settings...))
	require.IsType(t, &http2.SettingsFrame{}, read(t, f))
	require.NoError(t, f.WriteSettingsAck())
	require.True(t, read(t, f).(*http2.SettingsFrame).IsAck())
	return f
}

func read(t *testing.T, f *http2.Framer) http2.Frame {
	t.Helper()
	frame, err := f.ReadFrame()
	require.NoError(t, err)
	return frame
}

func request(t *testing.T, f *http2.Framer, id uint32, end bool, extra ...hpack.HeaderField) {
	t.Helper()
	headers(t, f, id, end, append([]hpack.HeaderField{{Name: ":method", Value: "POST"}, {Name: ":scheme", Value: "http"}, {Name: ":path", Value: "/"}, {Name: ":authority", Value: "localhost"}}, extra...)...)
}

func headers(t *testing.T, f *http2.Framer, id uint32, end bool, fields ...hpack.HeaderField) {
	t.Helper()
	var buf bytes.Buffer
	enc := hpack.NewEncoder(&buf)
	for _, h := range fields {
		require.NoError(t, enc.WriteField(h))
	}
	require.NoError(t, f.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: buf.Next(2), EndStream: end}))
	for buf.Len() > 0 {
		part := buf.Next(16384)
		require.NoError(t, f.WriteContinuation(id, buf.Len() == 0, part))
	}
}

func TestFlowControl(t *testing.T) {
	_, addr := listen(t, func(w http.ResponseWriter, r *http.Request) { io.Copy(w, r.Body) })
	f := raw(t, addr, http2.Setting{ID: http2.SettingInitialWindowSize, Val: 1})
	request(t, f, 1, false)
	require.NoError(t, f.WriteDataPadded(1, true, []byte("abc"), make([]byte, 4)))
	var credit uint32
	var body string
	for credit < 8 || body == "" {
		switch frame := read(t, f).(type) {
		case *http2.WindowUpdateFrame:
			require.Zero(t, frame.StreamID)
			credit += frame.Increment
		case *http2.DataFrame:
			body += string(frame.Data())
		}
	}
	require.EqualValues(t, 8, credit) // padding counts too
	require.Equal(t, "a", body)
	require.NoError(t, f.WriteSettings(http2.Setting{ID: http2.SettingInitialWindowSize, Val: 0}))
	require.True(t, read(t, f).(*http2.SettingsFrame).IsAck())
	require.NoError(t, f.WriteWindowUpdate(1, 3))
	last := read(t, f).(*http2.DataFrame)
	require.True(t, last.StreamEnded())
	require.Equal(t, "bc", string(last.Data()))
}

func TestCreditForManyStreams(t *testing.T) {
	const streams, size = 200, 64 << 10
	_, addr := listen(t, func(w http.ResponseWriter, r *http.Request) { w.Write(make([]byte, size)) })
	f := raw(t, addr)
	for i := range uint32(streams) {
		request(t, f, 2*i+1, true)
	}
	received := 0
	for received < 65535 { // the initial window of the connection
		if data, ok := read(t, f).(*http2.DataFrame); ok {
			received += len(data.Data())
		}
	}
	for i := range uint32(streams) {
		require.NoError(t, f.WriteWindowUpdate(2*i+1, size))
	}
	require.NoError(t, f.WriteWindowUpdate(0, streams*size))
	for received < streams*size {
		if data, ok := read(t, f).(*http2.DataFrame); ok {
			received += len(data.Data())
		}
	}
}

func TestWindowOverflow(t *testing.T) {
	_, addr := listen(t, func(w http.ResponseWriter, r *http.Request) {})
	f := raw(t, addr)
	request(t, f, 1, false)
	require.NoError(t, f.WriteWindowUpdate(1, 1<<31-1))
	require.Equal(t, http2.ErrCodeFlowControl, read(t, f).(*http2.RSTStreamFrame).ErrCode)
	require.NoError(t, f.WriteWindowUpdate(0, 1<<31-1))
	require.Equal(t, http2.ErrCodeFlowControl, read(t, f).(*http2.GoAwayFrame).ErrCode)
}

func TestShutdown(t *testing.T) {
	s, addr := listen(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") })
	called := make(chan struct{}, 2)
	s.RegisterOnShutdown(func() { called <- struct{}{} })
	f := raw(t, addr, http2.Setting{ID: http2.SettingInitialWindowSize, Val: 0})
	request(t, f, 1, true)
	require.IsType(t, &http2.MetaHeadersFrame{}, read(t, f))
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Shutdown(ctx) }()
	goaway := read(t, f).(*http2.GoAwayFrame)
	require.EqualValues(t, 1, goaway.LastStreamID)
	require.Equal(t, http2.ErrCodeNo, goaway.ErrCode)
	require.ErrorIs(t, <-done, context.DeadlineExceeded)
	require.Len(t, called, 1)
	request(t, f, 3, false) // sent before the client saw the GOAWAY
	require.NoError(t, f.WriteData(3, true, []byte("late")))
	update := read(t, f).(*http2.WindowUpdateFrame)
	require.Zero(t, update.StreamID)
	require.EqualValues(t, 4, update.Increment)
	require.NoError(t, f.WriteWindowUpdate(1, 2))
	last := read(t, f).(*http2.DataFrame)
	require.True(t, last.StreamEnded())
	require.Equal(t, "ok", string(last.Data()))
}

func TestLimits(t *testing.T) {
	_, addr := listen(t, func(w http.ResponseWriter, r *http.Request) { t.Error("incomplete request reached handler") })
	f := raw(t, addr)
	for id := uint32(1); id <= 2*maxStreams+1; id += 2 {
		request(t, f, id, false)
	}
	reset := read(t, f).(*http2.RSTStreamFrame)
	require.EqualValues(t, 2*maxStreams+1, reset.StreamID)
	require.Equal(t, http2.ErrCodeRefusedStream, reset.ErrCode)
	for id := uint32(1); id <= 2*maxStreams+1; id += 2 {
		require.NoError(t, f.WriteRSTStream(id, http2.ErrCodeCancel))
	}
	require.Equal(t, http2.ErrCodeEnhanceYourCalm, read(t, f).(*http2.GoAwayFrame).ErrCode)
}

// Many visitors share one of the proxy's connections, so nothing that one of
// them sends may close it.
func TestOneRequestHarmsNobodyElse(t *testing.T) {
	for name, tt := range map[string]struct {
		status string
		send   func(t *testing.T, f *http2.Framer)
	}{
		"large header": {"431", func(t *testing.T, f *http2.Framer) {
			request(t, f, 3, true, hpack.HeaderField{Name: "cookie", Value: strings.Repeat("a", 2*maxHeaders)})
		}},
		"large trailers": {"431", func(t *testing.T, f *http2.Framer) {
			request(t, f, 3, false)
			headers(t, f, 3, true, hpack.HeaderField{Name: "a", Value: strings.Repeat("a", 2*maxHeaders)})
		}},
		"trailers after a refused upload": {"413", func(t *testing.T, f *http2.Framer) {
			request(t, f, 3, false)
			for range 4 {
				require.NoError(t, f.WriteData(3, false, make([]byte, maxBody/4)))
				require.IsType(t, &http2.WindowUpdateFrame{}, read(t, f))
			}
			require.NoError(t, f.WriteData(3, false, []byte("a")))
			require.NoError(t, f.WriteHeaders(http2.HeadersFrameParam{StreamID: 3, EndStream: true, EndHeaders: true}))
		}},
		"upload with a bad header": {"", func(t *testing.T, f *http2.Framer) {
			request(t, f, 3, false, hpack.HeaderField{Name: "Upper-Case", Value: "a"})
			require.NoError(t, f.WriteData(3, true, []byte("body")))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			_, addr := listen(t, func(http.ResponseWriter, *http.Request) {})
			f := raw(t, addr)
			request(t, f, 1, false) // someone else's upload, still on its way
			tt.send(t, f)
			require.NoError(t, f.WriteData(1, true, nil))
			status := map[uint32]string{}
			for status[1] == "" {
				switch frame := read(t, f).(type) {
				case *http2.GoAwayFrame:
					t.Fatalf("connection closed for everyone: %v", frame.ErrCode)
				case *http2.MetaHeadersFrame:
					status[frame.StreamID] = frame.PseudoValue("status")
				}
			}
			require.Equal(t, "200", status[1])
			require.Equal(t, tt.status, status[3])
		})
	}
}

// pipe serves a connection without buffers, so a write waits until it is read.
func pipe(t *testing.T, h http.HandlerFunc) *http2.Framer {
	client, server := net.Pipe()
	t.Cleanup(func() { client.Close() })
	go serve(t.Context(), server, bufio.NewReader(server), h)
	f := http2.NewFramer(client, client)
	f.ReadMetaHeaders = hpack.NewDecoder(4096, nil)
	read(t, f)
	require.NoError(t, f.WriteSettings())
	read(t, f)
	return f
}

func TestSmallChunksDuringWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		f := pipe(t, func(http.ResponseWriter, *http.Request) { <-release })
		request(t, f, 1, false)
		request(t, f, 3, true)
		synctest.Wait()
		close(release)
		synctest.Wait() // the response to 3 is being written, and nobody reads it yet
		const chunks = 60_000
		for range chunks {
			require.NoError(t, f.WriteData(1, false, []byte("a")))
		}
		synctest.Wait()
		require.IsType(t, &http2.MetaHeadersFrame{}, read(t, f))
		require.EqualValues(t, chunks, read(t, f).(*http2.WindowUpdateFrame).Increment)
	})
}

func TestIdleConnectionStaysOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := pipe(t, func(http.ResponseWriter, *http.Request) {})
		time.Sleep(24 * time.Hour)
		request(t, f, 1, true)
		require.IsType(t, &http2.MetaHeadersFrame{}, read(t, f))
	})
}

// A client that is still sending credit when the server closes the connection
// would lose everything it hasn't read yet.
func TestShutdownDeliversEverything(t *testing.T) {
	const size = 2 << 20
	s, addr := listen(t, func(w http.ResponseWriter, r *http.Request) { w.Write(make([]byte, size)) })
	f := raw(t, addr, http2.Setting{ID: http2.SettingInitialWindowSize, Val: size})
	require.NoError(t, f.WriteWindowUpdate(0, size))
	request(t, f, 1, true)
	time.Sleep(200 * time.Millisecond) // the kernel now holds the whole response
	go s.Shutdown(t.Context())
	time.Sleep(100 * time.Millisecond)
	require.NoError(t, f.WriteWindowUpdate(0, 1))
	time.Sleep(100 * time.Millisecond)
	for received := 0; received < size; {
		if data, ok := read(t, f).(*http2.DataFrame); ok {
			received += len(data.Data())
		}
	}
}

func TestShutdownDespitePings(t *testing.T) {
	s, addr := listen(t, func(http.ResponseWriter, *http.Request) {})
	f := raw(t, addr)
	go func() {
		for f.WritePing(false, [8]byte{}) == nil {
			time.Sleep(50 * time.Millisecond)
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	require.NoError(t, s.Shutdown(ctx))
}

func TestDisconnect(t *testing.T) {
	canceled := make(chan struct{})
	_, addr := listen(t, func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(canceled)
	})
	t.Run("connection", func(t *testing.T) {
		f := raw(t, addr)
		request(t, f, 1, true)
		require.IsType(t, &http2.MetaHeadersFrame{}, read(t, f))
	})
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("handler still running after disconnect")
	}
}
