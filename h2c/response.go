package h2c

import (
	"context"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

type response struct {
	c *conn
	*stream
	header http.Header
	status int
	sent   bool
	buf    []byte
	notify chan bool
}

func (w *response) Header() http.Header { return w.header }
func (w *response) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
}

func (w *response) CloseNotify() <-chan bool {
	if w.notify == nil {
		w.notify = make(chan bool, 1)
		context.AfterFunc(w.req.Context(), func() { w.notify <- true })
	}
	return w.notify
}

func (w *response) Flush() {
	w.c.mu.Lock()
	if w.req.Context().Err() == nil {
		w.send(false)
		w.c.flush()
	}
	w.c.mu.Unlock()
}

func (w *response) Write(p []byte) (int, error) {
	if err := w.req.Context().Err(); err != nil {
		return 0, err
	}
	w.WriteHeader(200)
	if w.status == 204 || w.status == 304 {
		return 0, http.ErrBodyNotAllowed
	}
	n := len(p)
	for len(p) > 0 {
		size := min(len(p), (16<<10)-len(w.buf))
		w.buf = append(w.buf, p[:size]...)
		p = p[size:]
		if len(p) > 0 {
			w.Flush()
			if err := w.req.Context().Err(); err != nil {
				return n - len(p), err
			}
		}
	}
	return n, nil
}

func (w *response) finish() {
	p := recover()
	if p != nil && p != http.ErrAbortHandler {
		log.Printf("h2c: panic serving %s: %v", w.req.RemoteAddr, p)
	}
	c := w.c
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.streams[w.id] != nil {
		if p != nil {
			c.reset(w.id, http2.ErrCodeInternal)
		} else {
			w.send(true)
			c.remove(w.id)
		}
		c.flush()
	}
	c.running--
	if c.running == 0 {
		c.SetReadDeadline(time.Now().Add(idleTimeout))
		c.credit.Broadcast()
	}
}

func (w *response) send(end bool) {
	c := w.c
	w.WriteHeader(200)
	p := w.buf
	w.buf = w.buf[:0]
	if !w.sent {
		w.writeHeaders(p, end)
		w.sent = true
	} else if end && (w.req.Method == "HEAD" || len(p) == 0) {
		c.fr.WriteData(w.id, true, nil)
	}
	for len(p) > 0 && w.req.Method != "HEAD" && c.streams[w.id] != nil {
		if c.out.Len() > maxQueued {
			c.flush()
			// Another goroutine is writing. If the client is stuck, its write times out.
			for c.out.Len() > maxQueued && c.streams[w.id] != nil {
				c.credit.Wait()
			}
			continue
		}
		if c.window <= 0 || w.window <= 0 {
			c.flush()
			waiting := true
			timeout := time.AfterFunc(writeTimeout, func() {
				c.mu.Lock()
				defer c.mu.Unlock()
				if waiting && (c.window <= 0 || w.window <= 0) && c.streams[w.id] != nil {
					c.reset(w.id, http2.ErrCodeCancel)
					c.flush()
				}
			})
			for (c.window <= 0 || w.window <= 0) && c.streams[w.id] != nil {
				c.credit.Wait()
			}
			waiting = false
			timeout.Stop()
			continue
		}
		n := min(len(p), c.frameSize, c.window, w.window)
		c.window -= n
		w.window -= n
		c.fr.WriteData(w.id, end && n == len(p), p[:n])
		p = p[n:]
	}
}

func (w *response) writeHeaders(p []byte, end bool) {
	c := w.c
	h := w.header
	head := w.req.Method == "HEAD"
	if _, ok := h["Date"]; !ok {
		h.Set("Date", time.Now().UTC().Format(http.TimeFormat))
	}
	if w.status == 204 || w.status == 304 {
		h.Del("Content-Length")
	} else {
		if end && h.Get("Content-Length") == "" && (!head || len(p) > 0) {
			h.Set("Content-Length", strconv.Itoa(len(p)))
		}
		if _, ok := h["Content-Type"]; !ok && len(p) > 0 && h.Get("Content-Encoding") == "" {
			h.Set("Content-Type", http.DetectContentType(p))
		}
	}
	c.block.Reset()
	c.enc.WriteField(hpack.HeaderField{Name: ":status", Value: strconv.Itoa(w.status)})
	for k, values := range h {
		k = strings.ToLower(k)
		if hopHeader(k) || k == "te" || !httpguts.ValidHeaderFieldName(k) {
			continue
		}
		for _, v := range values {
			if httpguts.ValidHeaderFieldValue(v) {
				c.enc.WriteField(hpack.HeaderField{Name: k, Value: v})
			}
		}
	}
	b := c.block.Bytes()
	n := min(len(b), c.frameSize)
	c.fr.WriteHeaders(http2.HeadersFrameParam{
		StreamID: w.id, BlockFragment: b[:n], EndHeaders: n == len(b),
		EndStream: end && (head || len(p) == 0),
	})
	for len(b) > n {
		b = b[n:]
		n = min(len(b), c.frameSize)
		c.fr.WriteContinuation(w.id, n == len(b), b[:n])
	}
}
