package h2c

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"testing"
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

func request(t *testing.T, f *http2.Framer, id uint32, end bool) {
	t.Helper()
	var buf bytes.Buffer
	enc := hpack.NewEncoder(&buf)
	for _, h := range []hpack.HeaderField{{Name: ":method", Value: "POST"}, {Name: ":scheme", Value: "http"}, {Name: ":path", Value: "/"}, {Name: ":authority", Value: "localhost"}} {
		require.NoError(t, enc.WriteField(h))
	}
	require.NoError(t, f.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: buf.Bytes()[:2], EndStream: end}))
	require.NoError(t, f.WriteContinuation(id, true, buf.Bytes()[2:]))
}

func TestFlowControl(t *testing.T) {
	_, addr := listen(t, func(w http.ResponseWriter, r *http.Request) { io.Copy(w, r.Body) })
	f := raw(t, addr, http2.Setting{ID: http2.SettingInitialWindowSize, Val: 1})
	request(t, f, 1, false)
	require.NoError(t, f.WriteDataPadded(1, true, []byte("abc"), make([]byte, 4)))
	update := read(t, f).(*http2.WindowUpdateFrame)
	require.Zero(t, update.StreamID)
	require.EqualValues(t, 8, update.Increment)
	require.IsType(t, &http2.MetaHeadersFrame{}, read(t, f))
	require.Equal(t, "a", string(read(t, f).(*http2.DataFrame).Data()))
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
