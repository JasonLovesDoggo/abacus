// Package h2c serves Fly's cleartext HTTP/2 connections alongside HTTP/1.
package h2c

import (
	"bufio"
	"context"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"golang.org/x/net/http2"
)

// Server uses the same handler and shutdown deadline for both protocols.
type Server struct {
	*http.Server
	wg sync.WaitGroup
}

type listener struct {
	net.Listener
	done  <-chan struct{}
	ready chan net.Conn
	err   error
}

func (l *listener) Accept() (net.Conn, error) {
	select {
	case nc := <-l.ready:
		return nc, nil
	case <-l.done:
		return nil, l.err
	}
}

func (s *Server) Serve(ln net.Listener) error {
	ctx, stop := context.WithCancel(context.Background())
	h := s.Handler
	if h == nil {
		h = http.DefaultServeMux
	}
	l := &listener{Listener: ln, ready: make(chan net.Conn), done: ctx.Done()}
	s.wg.Go(func() {
		defer stop()
		for {
			nc, err := ln.Accept()
			if ne, ok := err.(net.Error); ok && ne.Temporary() { // such as too many open files
				log.Printf("h2c: accept: %v", err)
				time.Sleep(100 * time.Millisecond)
				continue
			}
			if err != nil {
				l.err = err
				return
			}
			s.wg.Go(func() { l.dispatch(ctx, nc, h) })
		}
	})
	return s.Server.Serve(l)
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func (l *listener) dispatch(ctx context.Context, nc net.Conn, h http.Handler) {
	stop := context.AfterFunc(ctx, func() { nc.Close() })
	nc.SetReadDeadline(time.Now().Add(5 * time.Second))
	r := bufio.NewReader(nc)
	p, err := r.Peek(4)
	if err == nil && string(p) == "PRI " {
		p, err = r.Peek(len(http2.ClientPreface))
	}
	stop()
	if err != nil {
		nc.Close()
		return
	}
	nc.SetReadDeadline(time.Time{})
	if string(p) == http2.ClientPreface {
		r.Discard(len(p))
		serve(ctx, nc, r, h)
		return
	}
	select {
	case l.ready <- bufferedConn{nc, r}:
	case <-ctx.Done():
		nc.Close()
	}
}

// Shutdown also waits for the connections that net/http never accepted.
func (s *Server) Shutdown(ctx context.Context) error {
	if err := s.Server.Shutdown(ctx); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
