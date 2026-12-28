package middleware

import (
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"pkg.jsn.cam/abacus/utils"
)

// Each IP may send 30 requests. The count resets when 10 seconds have passed
// since the last one that was allowed.
const (
	limit  = 30
	window = 10 // seconds
	policy = "30;w=10"
)

// limiter counts in memory. With several machines, each counts on its own.
type limiter struct {
	mu      sync.Mutex
	clients map[string]client
}

type client struct {
	used   int
	resets int64 // Unix time
}

func RateLimit() gin.HandlerFunc {
	l := &limiter{clients: make(map[string]client)}
	go func() {
		for now := range time.Tick(window * time.Second) {
			l.forgetIdle(now.Unix())
		}
	}()

	return func(c *gin.Context) {
		now := time.Now().Unix()
		allowed, remaining, resets := l.use(c.ClientIP(), now)
		c.Header("RateLimit-Remaining", strconv.Itoa(remaining))
		c.Header("RateLimit-Reset", strconv.FormatInt(resets, 10))
		c.Header("RateLimit-Policy", policy)

		if !allowed {
			wait := resets - now
			c.Header("Retry-After", strconv.FormatInt(wait, 10))
			utils.Fail(c, http.StatusTooManyRequests, fmt.Sprintf("Too many requests. Try again in %ds", wait))
			c.Abort()
		}
	}
}

// use takes one of the client's requests, if there are any left.
func (l *limiter) use(ip string, now int64) (allowed bool, remaining int, resets int64) {
	l.mu.Lock()
	defer l.mu.Unlock()

	c := l.clients[ip]
	if c.resets <= now {
		c.used = 0
	} else if c.used == limit {
		return false, 0, c.resets
	}

	c.used++
	c.resets = now + window
	l.clients[ip] = c

	return true, limit - c.used, c.resets
}

func (l *limiter) forgetIdle(now int64) {
	l.mu.Lock()
	defer l.mu.Unlock()

	for ip, c := range l.clients {
		if c.resets <= now {
			delete(l.clients, ip)
		}
	}
}
