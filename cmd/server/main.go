package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/alexghr/alexghr.me/internal/agent"
	"github.com/alexghr/alexghr.me/internal/config"
	"github.com/alexghr/alexghr.me/internal/state"
	"github.com/alexghr/alexghr.me/internal/web"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	cfg, err := config.FromEnv()
	if err != nil {
		logger.Error("config issue", "error", err)
		os.Exit(1)
	}

	if err := run(logger, cfg); err != nil {
		logger.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger, cfg config.Config) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	dbPath := filepath.Join(cfg.StateDir, "db.sqlite3")
	db, err := state.Open(ctx, dbPath, 1, false)
	if err != nil {
		return err
	}
	defer func() {
		if err := db.Close(); err != nil {
			logger.Error("close database", "error", err)
		}
	}()

	if err := db.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate db: %w", err)
	}

	roDB, err := state.Open(ctx, dbPath, 4, true)
	if err != nil {
		return err
	}
	defer func() {
		if err := roDB.Close(); err != nil {
			logger.Error("close ro database", "error", err)
		}
	}()

	webHandler, err := web.NewHTTPHandler(db, logger, web.HandlerOptions{
		PublicURL:       cfg.PublicURL,
		RateLimitBurst:  cfg.RateLimitBurst,
		RateLimitRefill: cfg.RateLimitRefill,
		AdminPassword:   cfg.AdminPassword,
		DraftPassword:   cfg.DraftPassword,
		Debug:           cfg.Debug,
	})
	if err != nil {
		return fmt.Errorf("http handler: %w", err)
	}

	mcpHandler, err := agent.NewMCPHandler(roDB, cfg.MCPToken)
	if err != nil {
		return fmt.Errorf("mcp handler: %w", err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	errCh := make(chan error, 2)

	start := func(name string, h http.Handler, listenAddr string) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := runServer(runCtx, logger, name, h, listenAddr, cfg.Debug); err != nil {
				errCh <- err
				cancel()
			}
		}()
	}

	start("website", webHandler, cfg.ListenAddr)
	start("mcp", mcpHandler, cfg.MCPListenAddr)

	wg.Wait()
	close(errCh)

	var errs []error
	for err := range errCh {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func runServer(ctx context.Context, logger *slog.Logger, name string, h http.Handler, listenAddr string, debug bool) error {
	server := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    http.DefaultMaxHeaderBytes,
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
	}

	if !debug {
		server.WriteTimeout = 15 * time.Second
	}

	listener, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", name, err)
	}

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- server.Serve(listener)
	}()

	logger.Info(name+" listening", "version", config.Version, "url", "http://"+listener.Addr().String())

	select {
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve %s: %w", name, err)
		}
		return nil
	case <-ctx.Done():
		logger.Info("shutting down " + name)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := server.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shut down %s: %w", name, err)
	}

	if err := <-serveErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve %s: %w", name, err)
	}

	return nil
}
