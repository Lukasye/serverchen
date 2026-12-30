// Package server is all of serverchen: the public site and the admin page to manage it.
package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// shutdownTime is how long running requests may take to finish. Docker kills the process after 10 seconds.
const shutdownTime = 5 * time.Second

// Run starts both servers and returns when the process is told to stop, or when it cannot go on.
func Run() error {
	if err := loadConfig(); err != nil {
		return err
	}
	if err := loadUsers(); err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.siteDir, 0o755); err != nil {
		return err
	}
	sweepTmp()
	loadSettings()
	loadStats()
	go every(time.Minute, saveStats)
	go every(window, sweepHits)
	defer saveStats()

	servers := []*http.Server{siteServer(), adminServer()}
	errs := make(chan error, len(servers))
	for _, s := range servers {
		go func() { errs <- s.ListenAndServe() }()
	}
	fmt.Printf("site  http://%s:%d  (content: %s)\n", cfg.siteHost, cfg.sitePort, cfg.siteDir)
	fmt.Printf("admin http://%s:%d\n", cfg.adminHost, cfg.adminPort)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
	}
	stop() // a second signal ends the process at once
	return shutdown(servers)
}

// shutdown lets running requests finish, but not forever.
func shutdown(servers []*http.Server) error {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTime)
	defer cancel()
	done := make(chan error, len(servers))
	for _, s := range servers {
		go func() {
			err := s.Shutdown(ctx)
			if errors.Is(err, context.DeadlineExceeded) {
				err = s.Close()
			}
			done <- err
		}()
	}
	var err error
	for range servers {
		err = errors.Join(err, <-done)
	}
	return err
}

func every(d time.Duration, fn func()) {
	for range time.Tick(d) {
		fn()
	}
}
