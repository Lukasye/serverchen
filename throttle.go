package main

import (
	"sync"
	"time"
)

// Per-client request limit for the public site: at most perMinute requests per IP in a fixed
// 60 s window. Behind a reverse proxy every request has the proxy's IP, so the limit then
// applies to all visitors together.
const window = time.Minute

type hit struct {
	start time.Time
	n     int
}

var (
	hitsMu sync.Mutex
	hits   = map[string]*hit{}
)

func startThrottleSweeper() {
	go func() {
		for range time.Tick(window) {
			hitsMu.Lock()
			now := time.Now()
			for ip, h := range hits {
				if now.Sub(h.start) >= window {
					delete(hits, ip)
				}
			}
			hitsMu.Unlock()
		}
	}()
}

// throttle counts one request. Returns 0 to let it through, else the seconds until the client may retry.
func throttle(ip string) int {
	t := getSettings().Throttle
	if !t.Enabled {
		return 0
	}
	hitsMu.Lock()
	defer hitsMu.Unlock()
	now := time.Now()
	h := hits[ip]
	if h == nil || now.Sub(h.start) >= window {
		h = &hit{start: now}
		hits[ip] = h
	}
	h.n++
	if h.n <= t.PerMinute {
		return 0
	}
	wait := int((h.start.Add(window).Sub(now) + time.Second - 1) / time.Second)
	if wait < 1 {
		wait = 1
	}
	return wait
}
