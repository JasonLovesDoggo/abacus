package h2c

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/http/httpguts"
	"golang.org/x/net/http2"
)

func hopHeader(name string) bool {
	switch name {
	case "connection", "proxy-connection", "keep-alive", "transfer-encoding", "upgrade":
		return true
	}
	return false
}

func (c *conn) headers(f *http2.MetaHeadersFrame, s *stream) error {
	id := f.StreamID
	if id <= c.last && s == nil && len(f.PseudoFields()) == 0 {
		return nil // trailers of an upload that was already refused
	}
	if id%2 == 0 || (id <= c.last && s == nil) {
		return errProtocol
	}
	trailers := s != nil
	if !trailers {
		c.last = id
		if len(c.streams) >= maxStreams || c.running >= maxStreams {
			c.reset(id, http2.ErrCodeRefusedStream)
			return nil
		}
	} else if s.cancel != nil {
		c.reset(id, http2.ErrCodeStreamClosed)
		return nil
	}
	badTrailers := trailers && (!f.StreamEnded() || len(f.PseudoFields()) != 0)
	if f.Priority.StreamDep == id || badTrailers {
		c.reset(id, http2.ErrCodeProtocol)
		return nil
	}
	size := 0
	for _, field := range f.Fields {
		size += int(field.Size())
	}
	if f.Truncated || size > maxHeaders {
		if !trailers {
			s = &stream{id: id, req: &http.Request{}}
		}
		c.refuse(s, http.StatusRequestHeaderFieldsTooLarge, f.StreamEnded())
		return nil
	}
	h := make(http.Header)
	for _, field := range f.RegularFields() {
		if hopHeader(field.Name) || (field.Name == "te" && !strings.EqualFold(field.Value, "trailers")) {
			c.reset(id, http2.ErrCodeProtocol)
			return nil
		}
		h.Add(field.Name, field.Value)
	}
	if trailers {
		s.req.Trailer = h
		c.start(s)
		return nil
	}
	method, path, scheme := f.PseudoValue("method"), f.PseudoValue("path"), f.PseudoValue("scheme")
	u, err := url.ParseRequestURI(path)
	if err != nil || !httpguts.ValidHeaderFieldName(method) ||
		(scheme != "http" && scheme != "https") || f.PseudoValue("protocol") != "" {
		c.reset(id, http2.ErrCodeProtocol)
		return nil
	}
	host := f.PseudoValue("authority")
	if host == "" {
		host = h.Get("Host")
	}
	if !httpguts.ValidHostHeader(host) {
		c.reset(id, http2.ErrCodeProtocol)
		return nil
	}
	h.Del("Host")
	if cookies := h.Values("Cookie"); len(cookies) > 1 {
		h.Set("Cookie", strings.Join(cookies, "; "))
	}
	req := &http.Request{
		Method: method, URL: u, RequestURI: path, Host: host, Header: h,
		Proto: "HTTP/2.0", ProtoMajor: 2, RemoteAddr: c.RemoteAddr().String(), Body: http.NoBody,
	}
	s = &stream{id: id, window: c.initial, req: req}
	c.streams[id] = s
	if f.StreamEnded() {
		c.start(s)
	} else if strings.EqualFold(h.Get("Expect"), "100-continue") {
		w := response{c: c, stream: s, header: make(http.Header), status: http.StatusContinue}
		w.writeHeaders(nil, false)
	}
	return nil
}

// refuse answers a request without running the handler.
func (c *conn) refuse(s *stream, status int, ended bool) {
	w := response{c: c, stream: s, header: make(http.Header), status: status}
	w.writeHeaders(nil, true)
	if !ended {
		c.fr.WriteRSTStream(s.id, http2.ErrCodeNo)
	}
	c.remove(s.id)
}

// returnCredit lets the client send as much again, padding included. Until the
// next write, all streams together can use at most the initial connection window.
func (c *conn) returnCredit(f *http2.DataFrame) error {
	c.uncredited += int(f.Length)
	if c.uncredited > 65535 {
		return errFlow
	}
	return nil
}

func (c *conn) data(f *http2.DataFrame, s *stream) error {
	if f.StreamID > c.last {
		return errProtocol
	}
	if err := c.returnCredit(f); err != nil {
		return err
	}
	if s == nil || s.cancel != nil {
		c.reset(f.StreamID, http2.ErrCodeStreamClosed)
		return nil
	}
	if s.body.Len()+len(f.Data()) > maxBody {
		c.refuse(s, http.StatusRequestEntityTooLarge, f.StreamEnded())
		return nil
	}
	s.body.Write(f.Data())
	if f.StreamEnded() {
		c.start(s)
	}
	return nil
}

// Abacus only takes small bodies. Wait for END_STREAM so the reader never
// has to wait for a handler to consume DATA.
func (c *conn) start(s *stream) {
	r := s.req
	r.ContentLength = int64(s.body.Len())
	if values := r.Header.Values("Content-Length"); len(values) > 0 {
		n, err := strconv.ParseUint(values[0], 10, 63)
		if len(values) != 1 || err != nil || int64(n) != r.ContentLength {
			c.reset(s.id, http2.ErrCodeProtocol)
			return
		}
	}
	if s.body.Len() > 0 {
		r.Body = io.NopCloser(&s.body)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.req = r.WithContext(ctx)
	c.running++
	select {
	case c.idle <- s:
	default:
		go c.work(s)
	}
}

// work runs handlers until the connection ends. A new goroutine for each would
// have to grow its stack every time.
func (c *conn) work(s *stream) {
	for ; s != nil; s = <-c.idle {
		c.run(s)
	}
}

func (c *conn) run(s *stream) {
	w := &response{c: c, stream: s, header: make(http.Header)}
	defer w.finish()
	c.handler.ServeHTTP(w, s.req)
}
