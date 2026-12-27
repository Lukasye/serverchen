// serverchen: a tiny static-site host with a password-protected admin page.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
)

// examplePassword is the placeholder in .env.example. It is public, so it must never work.
const examplePassword = "change-me-min-8-chars"

func fatal(msg string) {
	fmt.Fprintln(os.Stderr, msg)
	os.Exit(1)
}

func main() {
	if err := loadConfig(); err != nil {
		fatal(err.Error())
	}
	if len(cfg.password) < 8 {
		fatal("ADMIN_PASSWORD must be set (min 8 chars). See .env.example")
	}
	if cfg.password == examplePassword {
		fatal("ADMIN_PASSWORD is still the example value from .env.example. Choose your own")
	}
	if cfg.sitePort == cfg.adminPort {
		fatal("SITE_PORT and ADMIN_PORT must differ")
	}
	if err := os.MkdirAll(cfg.siteDir, 0o755); err != nil {
		fatal(err.Error())
	}
	sweepTmp()
	loadSettings()
	loadStats()
	startThrottleSweeper()

	site, admin := siteServer(), adminServer()
	errs := make(chan error, 2)
	for _, s := range []*http.Server{site, admin} {
		go func() { errs <- s.ListenAndServe() }()
	}
	fmt.Printf("site  http://%s:%d  (content: %s)\n", cfg.siteHost, cfg.sitePort, cfg.siteDir)
	fmt.Printf("admin http://%s:%d\n", cfg.adminHost, cfg.adminPort)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	select {
	case <-ctx.Done():
	case err := <-errs:
		if !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, err)
			saveStats()
			os.Exit(1)
		}
	}
	site.Close()
	admin.Close()
	saveStats()
}
