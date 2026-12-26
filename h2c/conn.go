package h2c

import (
	"bufio"
	"bytes"
	"context"
	"math"
	"net"
	"net/http"
	"runtime"
	"sync"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

const (
	maxStreams   = 1000
	maxHeaders   = 64 << 10
	maxBody      = 64 << 10
	maxQueued    = 256 << 10 // handlers wait while more than this is waiting to be written
	writeTimeout = 10 * time.Second
	errProtocol  = http2.ConnectionError(http2.ErrCodeProtocol)
	errFlow      = http2.ConnectionError(http2.ErrCodeFlowControl)
)

type conn struct {
	net.Conn
	handler http.Handler
	fr      *http2.Framer

	// The reader and handlers share the encoder, output and stream state.
	mu                 sync.Mutex
	credit             sync.Cond
	streams            map[uint32]*stream
	last               uint32
	running            int
	idle               chan *stream // goroutines that can run another handler
	draining, peerDone bool
	resets             int
	resetAt            time.Time

	enc                        *hpack.Encoder
	block, out, batch          bytes.Buffer
	writing                    bool
	uncredited                 int // received since the last write
	window, initial, frameSize int
}

type stream struct {
	id     uint32
	window int
	req    *http.Request
	body   bytes.Buffer
	cancel context.CancelFunc // non-nil once the handler starts
}

func serve(ctx context.Context, nc net.Conn, r *bufio.Reader, h http.Handler) {
	c := &conn{
		Conn: nc, handler: h, streams: make(map[uint32]*stream), idle: make(chan *stream),
		window: 65535, initial: 65535, frameSize: 16384,
	}
	c.credit.L = &c.mu
	c.enc = hpack.NewEncoder(&c.block)
	c.fr = http2.NewFramer(&c.out, r)
	c.fr.SetReuseFrames()
	c.fr.SetMaxReadFrameSize(16384)
	c.fr.ReadMetaHeaders = hpack.NewDecoder(4096, nil)
	c.fr.MaxHeaderListSize = http.DefaultMaxHeaderBytes // more than this closes the connection

	c.mu.Lock()
	defer c.mu.Unlock()
	defer c.waitForHandlers()
	c.fr.WriteSettings(http2.Setting{ID: http2.SettingMaxConcurrentStreams, Val: maxStreams},
		http2.Setting{ID: http2.SettingMaxHeaderListSize, Val: maxHeaders},
		// Far more than maxBody, so no upload has to wait for credit of its own.
		http2.Setting{ID: http2.SettingInitialWindowSize, Val: 1 << 20})
	stop := context.AfterFunc(ctx, func() {
		c.mu.Lock()
		c.draining = true
		c.fr.WriteGoAway(c.last, http2.ErrCodeNo, nil)
		c.flush()
		c.mu.Unlock()
	})
	defer stop()
	c.flush()
	for first := true; ; first = false {
		c.mu.Unlock()
		f, err := c.fr.ReadFrame()
		c.mu.Lock()
		if err == nil {
			err = c.frame(f, first)
		}
		if err == http2.ErrFrameTooLarge {
			err = http2.ConnectionError(http2.ErrCodeFrameSize)
		}
		switch e := err.(type) {
		case nil:
		case http2.StreamError:
			c.last = max(c.last, e.StreamID)
			c.reset(e.StreamID, e.Code)
		case http2.ConnectionError:
			c.fr.WriteGoAway(c.last, http2.ErrCode(e), nil)
			c.flush()
			return
		default:
			return
		}
		c.flush()
	}
}

func (c *conn) waitForHandlers() {
	c.abort()
	for c.running > 0 {
		c.credit.Wait()
	}
	close(c.idle)
}

func (c *conn) abort() {
	c.Close()
	for id := range c.streams {
		c.remove(id)
	}
}

// flush writes out everything queued. While one goroutine writes, others only
// add to the queue.
func (c *conn) flush() {
	if c.out.Len() > 1<<20 {
		c.abort()
		return
	}
	if c.writing {
		return
	}
	c.writing = true
	// Let handlers that are about to finish add their responses. One big write
	// costs far less than many small ones.
	c.mu.Unlock()
	runtime.Gosched()
	c.mu.Lock()
	for c.out.Len() > 0 || c.uncredited > 0 {
		if c.uncredited > 0 {
			c.fr.WriteWindowUpdate(0, uint32(c.uncredited))
			c.uncredited = 0
		}
		c.out, c.batch = c.batch, c.out
		if c.batch.Len() > maxQueued {
			c.credit.Broadcast()
		}
		c.mu.Unlock()
		c.SetWriteDeadline(time.Now().Add(writeTimeout))
		_, err := c.Write(c.batch.Bytes())
		c.batch.Reset()
		c.mu.Lock()
		if err != nil {
			c.abort()
			break
		}
	}
	c.writing = false
	if c.draining && len(c.streams) == 0 {
		// Let the client close first. Closing now could throw away responses
		// that are still on their way.
		time.AfterFunc(time.Second, func() { c.Close() })
	}
}

func (c *conn) remove(id uint32) {
	if s := c.streams[id]; s != nil && s.cancel != nil {
		s.cancel()
		c.credit.Broadcast()
	}
	delete(c.streams, id)
}

func (c *conn) reset(id uint32, code http2.ErrCode) {
	c.remove(id)
	c.fr.WriteRSTStream(id, code)
}

func (c *conn) frame(f http2.Frame, first bool) error {
	if sf, ok := f.(*http2.SettingsFrame); first && (!ok || sf.IsAck()) {
		return errProtocol
	}
	id := f.Header().StreamID
	if id > c.last && (c.draining || c.peerDone) {
		if data, ok := f.(*http2.DataFrame); ok {
			return c.returnCredit(data)
		}
		return nil
	}
	s := c.streams[id]
	switch f := f.(type) {
	case *http2.SettingsFrame:
		if f.IsAck() {
			return nil
		}
		if err := f.ForeachSetting(c.setting); err != nil {
			return err
		}
		c.fr.WriteSettingsAck()
	case *http2.PingFrame:
		if !f.IsAck() {
			c.fr.WritePing(true, f.Data)
		}
	case *http2.GoAwayFrame:
		c.peerDone = true
	case *http2.PushPromiseFrame:
		return errProtocol
	case *http2.PriorityFrame:
		if f.StreamDep == id {
			c.reset(id, http2.ErrCodeProtocol)
		}
	case *http2.RSTStreamFrame:
		if id > c.last {
			return errProtocol
		}
		c.remove(id)
		if time.Now().After(c.resetAt) {
			c.resetAt = time.Now().Add(time.Second)
			c.resets = 0
		}
		c.resets++
		if c.resets > maxStreams {
			return http2.ConnectionError(http2.ErrCodeEnhanceYourCalm)
		}
	case *http2.WindowUpdateFrame:
		if id > c.last {
			return errProtocol
		}
		if id == 0 {
			c.window += int(f.Increment)
			if c.window > math.MaxInt32 {
				return errFlow
			}
		} else if s != nil {
			s.window += int(f.Increment)
			if s.window > math.MaxInt32 {
				c.reset(id, http2.ErrCodeFlowControl)
			}
		}
		c.credit.Broadcast()
	case *http2.MetaHeadersFrame:
		return c.headers(f, s)
	case *http2.DataFrame:
		return c.data(f, s)
	}
	return nil
}

func (c *conn) setting(v http2.Setting) error {
	if err := v.Valid(); err != nil {
		return err
	}
	switch v.ID {
	case http2.SettingHeaderTableSize:
		c.enc.SetMaxDynamicTableSize(v.Val)
	case http2.SettingMaxFrameSize:
		c.frameSize = min(int(v.Val), 64<<10)
	case http2.SettingInitialWindowSize:
		for _, s := range c.streams {
			s.window += int(v.Val) - c.initial
			if s.window > math.MaxInt32 {
				return errFlow
			}
		}
		c.initial = int(v.Val)
		c.credit.Broadcast()
	}
	return nil
}
