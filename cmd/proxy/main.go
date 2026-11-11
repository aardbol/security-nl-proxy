// Command proxy is a personal, read-only mobile reading proxy for security.nl.
//
// It answers the exact URL shapes upstream uses, so a URLCheck rewrite of
// www.security.nl to this host needs no path rules: a tap in the RSS reader
// opens a phone-width page with the article and its comments, fetched fresh
// (within a small TTL) at open time. Nothing is written upstream; nothing
// about the reader is logged.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/aardbol/security-nl-proxy/internal/httpapi"
	"github.com/aardbol/security-nl-proxy/internal/source"
)

// Set via -ldflags at build time.
var (
	version   = "dev"
	commit    = "none"
	treeState = "unknown"
)

type config struct {
	addr        string
	upstream    string
	ttl         time.Duration
	cacheMaxKB  int
	fetchConcur int
	userAgent   string
}

func main() {
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Printf("%s (commit %s, tree %s)\n", version, commit, treeState)
		return
	}
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	})))

	cfg, err := loadConfig()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}

	src, err := source.New(source.Config{
		BaseURL:     cfg.upstream,
		UserAgent:   cfg.userAgent,
		Concurrency: cfg.fetchConcur,
	})
	if err != nil {
		return fmt.Errorf("source: %w", err)
	}

	api, err := httpapi.New(httpapi.Config{
		Source:       src,
		TTL:          cfg.ttl,
		CacheMaxKB:   cfg.cacheMaxKB,
		UpstreamBase: cfg.upstream,
	})
	if err != nil {
		return fmt.Errorf("api: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	srv := &http.Server{
		Addr:              cfg.addr,
		Handler:           api.Handler(version),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	serveErr := make(chan error, 1)
	go func() {
		slog.Info("listening",
			"addr", cfg.addr,
			"upstream", cfg.upstream,
			"ttl", cfg.ttl.String(),
			"user_agent", src.UserAgent(),
			"version", version,
			"commit", commit,
			"tree_state", treeState,
		)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()

	select {
	case err := <-serveErr:
		return fmt.Errorf("listen: %w", err)
	case <-ctx.Done():
		slog.Info("shutdown requested")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

func loadConfig() (config, error) {
	cfg := config{
		addr:        env("ADDR", ":8080"),
		upstream:    env("UPSTREAM_BASE_URL", source.DefaultBaseURL),
		ttl:         60 * time.Second,
		cacheMaxKB:  64 << 10,
		fetchConcur: 2,
		userAgent:   os.Getenv("USER_AGENT"),
	}
	cfg.upstream = strings.TrimRight(cfg.upstream, "/")
	u, err := url.Parse(cfg.upstream)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return config{}, fmt.Errorf("UPSTREAM_BASE_URL must be absolute, got %q", cfg.upstream)
	}
	if cfg.ttl, err = envDuration("CACHE_TTL", cfg.ttl); err != nil {
		return config{}, err
	}
	if cfg.cacheMaxKB, err = envInt("CACHE_MAX_KB", cfg.cacheMaxKB); err != nil {
		return config{}, err
	}
	if cfg.fetchConcur, err = envInt("FETCH_CONCURRENCY", cfg.fetchConcur); err != nil {
		return config{}, err
	}
	if cfg.ttl <= 0 {
		return config{}, errors.New("CACHE_TTL must be positive")
	}
	if cfg.fetchConcur < 1 {
		return config{}, errors.New("FETCH_CONCURRENCY must be at least 1")
	}
	return cfg, nil
}

func env(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}

func envDuration(key string, fallback time.Duration) (time.Duration, error) {
	raw, ok := os.LookupEnv(key)
	if !ok || raw == "" {
		return fallback, nil
	}
	v, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return v, nil
}

func envInt(key string, fallback int) (int, error) {
	raw, ok := os.LookupEnv(key)
	if !ok || raw == "" {
		return fallback, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return v, nil
}
