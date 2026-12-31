package server

import (
	"container/list"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/rsxdalv/pository/go/internal/js"
)

// limiter is @fastify/rate-limit's local store: fixed windows starting at a
// key's first request, at most `size` keys.
type limiter struct {
	max    float64
	window time.Duration
	size   int

	mu   sync.Mutex
	keys map[string]*list.Element
	lru  *list.List
}

type window struct {
	key     string
	current float64
	start   time.Time
}

func newLimiter(max float64, w time.Duration, size int) *limiter {
	return &limiter{max: max, window: w, size: size, keys: map[string]*list.Element{}, lru: list.New()}
}

func (l *limiter) hit(key string, now time.Time) (current float64, ttl time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.keys[key]
	if e == nil {
		if l.lru.Len() >= l.size {
			old := l.lru.Back()
			delete(l.keys, old.Value.(*window).key)
			l.lru.Remove(old)
		}
		l.keys[key] = l.lru.PushFront(&window{key, 1, now})
		return 1, l.window
	}
	l.lru.MoveToFront(e)
	w := e.Value.(*window)
	if !w.start.Add(l.window).After(now) {
		w.current, w.start = 1, now
		return 1, l.window
	}
	w.current++
	return w.current, l.window - now.Sub(w.start)
}

// retryIn is ms.format(seconds*1000, true).
func retryIn(seconds float64) string {
	unit, n := "second", seconds
	switch {
	case seconds < 1:
		return strconv.Itoa(int(seconds*1000)) + " ms"
	case seconds >= 60:
		unit, n = "minute", seconds/60
	}
	n = math.Floor(n + 0.5)
	if n != 1 {
		unit += "s"
	}
	return js.FormatNumber(n) + " " + unit
}

func (s *Server) rateLimit(c *request) bool {
	key := ""
	if c.apiKey != nil && js.Truthy(c.apiKey.Val("id")) {
		key = js.ToString(c.apiKey.Val("id"))
	} else if c.claims != nil {
		key = "oidc:" + c.claims.Field("repository")
	} else {
		key = c.ip
	}
	current, ttl := s.limiter.hit(key, time.Now())
	seconds := math.Ceil(float64(ttl.Milliseconds()) / 1000)
	h := c.w.Header()
	set := func(k, v string) { h[k] = []string{v} } // lower-case, as Fastify sends them
	exceeded := current > s.limiter.max
	set("x-ratelimit-limit", js.FormatNumber(s.limiter.max))
	set("x-ratelimit-remaining", js.FormatNumber(math.Max(0, s.limiter.max-current)))
	set("x-ratelimit-reset", js.FormatNumber(seconds))
	if !exceeded {
		return true
	}
	set("retry-after", js.FormatNumber(seconds))
	c.fail(429, "", "Rate limit exceeded, retry in "+retryIn(seconds))
	return false
}
