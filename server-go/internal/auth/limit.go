package auth

import (
	"fmt"
	"sync"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

// limiter: fixed windows per key ("login-ip:1.2.3.4", "login-user:name", "register-ip:…"), in memory.
type limiter struct {
	mu sync.Mutex
	m  map[string]*window
}

type window struct {
	n     int
	reset time.Time
}

func newLimiter() *limiter { return &limiter{m: map[string]*window{}} }

// hit counts one attempt; it fails with 429 once max attempts fell into the current window.
func (l *limiter) hit(key string, max int, per time.Duration, now time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.m) > 10000 { // drop finished windows so the map cannot grow without bound
		for k, w := range l.m {
			if now.After(w.reset) {
				delete(l.m, k)
			}
		}
	}
	w := l.m[key]
	if w == nil || now.After(w.reset) {
		w = &window{reset: now.Add(per)}
		l.m[key] = w
	}
	if w.n >= max {
		mins := int(w.reset.Sub(now).Minutes()) + 1
		return httpx.Errf(429, "%s", fmt.Sprintf("尝试次数过多，请 %d 分钟后再试", mins))
	}
	w.n++
	return nil
}

func (l *limiter) clear(key string) {
	l.mu.Lock()
	delete(l.m, key)
	l.mu.Unlock()
}
