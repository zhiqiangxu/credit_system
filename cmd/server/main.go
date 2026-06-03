package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/credit-system/mvp/internal/api"
	"github.com/credit-system/mvp/internal/api/handler"
	"github.com/credit-system/mvp/internal/api/middleware"
	"github.com/credit-system/mvp/internal/config"
	"github.com/credit-system/mvp/internal/gateway/mock"
	"github.com/credit-system/mvp/internal/repo"
	"github.com/credit-system/mvp/internal/service"
	"github.com/credit-system/mvp/internal/workers"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "fatal:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	log := newLogger(cfg.LogLevel)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	pool, err := newPool(ctx, cfg)
	if err != nil {
		return fmt.Errorf("pgxpool: %w", err)
	}
	defer pool.Close()
	if err := waitForDB(ctx, pool, 30*time.Second); err != nil {
		return fmt.Errorf("db ping: %w", err)
	}

	repos := repo.New(pool)
	gw := mock.New()

	purchaseSvc := service.NewPurchase(repos, gw)
	webhookSvc := service.NewWebhook(repos, []byte(cfg.GatewaySecret), cfg.WebhookTolerance, log)
	creditSvc := service.NewCredit(repos)
	signupSvc := service.NewSignup(repos)
	reservationSvc := service.NewReservation(repos, cfg.ReservationDefaultTTL)

	rateLimiter, err := middleware.NewRateLimit(cfg.RateLimitRPS, cfg.RateLimitBurst, cfg.RateLimitCapacity)
	if err != nil {
		return fmt.Errorf("rate limiter: %w", err)
	}

	deps := api.Deps{
		Repos:         repos,
		UsersH:        handler.NewUsers(),
		SignupH:       handler.NewSignup(signupSvc),
		PurchasesH:    handler.NewPurchases(purchaseSvc),
		CreditsH:      handler.NewCredits(creditSvc),
		ReservationsH: handler.NewReservations(reservationSvc),
		WebhooksH:     handler.NewWebhooks(webhookSvc),
		RateLimiter:   rateLimiter,
		Log:           log,
	}
	if !cfg.IsProduction() {
		// Test fixture lives on the internal listener but drives webhooks at
		// the public listener — pass the public base URL explicitly.
		publicBase := "http://127.0.0.1:" + cfg.Port
		deps.TestGatewayH = handler.NewTestGateway(gw, []byte(cfg.GatewaySecret), publicBase)
	}

	// Background workers: idempotency-key TTL reaper + expired-purchase sweeper
	// + expired-reservation reaper (releases held credits back to user).
	// workersWg lets us wait for in-flight ticks to finish before pool.Close()
	// so a mid-query sweep doesn't race connection teardown on SIGTERM.
	workersWg := workers.Start(ctx, pool, log.With("component", "workers"), workers.Config{
		IdempotencyTTL:        cfg.IdempotencyTTL,
		IdempotencySweepEvery: cfg.IdempotencySweepEvery,
		PurchaseExpiry:        cfg.PurchaseExpiry,
		PurchaseSweepEvery:    cfg.PurchaseSweepEvery,
		ReservationSweepEvery: cfg.ReservationSweepEvery,
	})

	mkServer := func(addr string, h http.Handler) *http.Server {
		return &http.Server{
			Addr:              addr,
			Handler:           h,
			ReadHeaderTimeout: cfg.HTTPReadHeaderTimeout,
			ReadTimeout:       cfg.HTTPReadTimeout,
			WriteTimeout:      cfg.HTTPWriteTimeout,
			IdleTimeout:       cfg.HTTPIdleTimeout,
			MaxHeaderBytes:    cfg.HTTPMaxHeaderBytes,
		}
	}
	publicSrv := mkServer(":"+cfg.Port, api.NewPublicRouter(deps))
	internalSrv := mkServer(":"+cfg.InternalPort, api.NewInternalRouter(deps))

	errCh := make(chan error, 2)
	startListener := func(name string, srv *http.Server) {
		log.Info("listener starting", "name", name, "addr", srv.Addr, "env", cfg.Env)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("%s listener: %w", name, err)
		}
	}
	go startListener("public", publicSrv)
	go startListener("internal", internalSrv)

	select {
	case err := <-errCh:
		// One listener died — tear down the other and exit non-zero.
		_ = publicSrv.Close()
		_ = internalSrv.Close()
		return err
	case <-ctx.Done():
		log.Info("shutting down both listeners")
	}
	shutdownCtx, sCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer sCancel()
	// Drain both concurrently; whichever finishes first doesn't block the other.
	done := make(chan error, 2)
	go func() { done <- publicSrv.Shutdown(shutdownCtx) }()
	go func() { done <- internalSrv.Shutdown(shutdownCtx) }()
	var shutdownErr error
	for i := 0; i < 2; i++ {
		if err := <-done; err != nil && shutdownErr == nil {
			shutdownErr = err
		}
	}

	// Workers respect ctx.Done() (cancelled by signal); wait for them to
	// finish their current tick before pool.Close() runs (deferred above).
	// 10s upper bound prevents a stuck worker from hanging shutdown forever.
	waited := make(chan struct{})
	go func() { workersWg.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(10 * time.Second):
		log.Warn("workers did not exit within 10s; closing pool anyway")
	}
	return shutdownErr
}

func newPool(ctx context.Context, cfg *config.Config) (*pgxpool.Pool, error) {
	pcfg, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse pool config: %w", err)
	}
	pcfg.MaxConns = cfg.PGMaxConns
	pcfg.MinConns = cfg.PGMinConns
	pcfg.MaxConnLifetime = cfg.PGMaxConnLifetime
	pcfg.MaxConnIdleTime = cfg.PGMaxConnIdleTime
	pcfg.HealthCheckPeriod = cfg.PGHealthCheckPeriod
	return pgxpool.NewWithConfig(ctx, pcfg)
}

func waitForDB(ctx context.Context, pool *pgxpool.Pool, total time.Duration) error {
	deadline := time.Now().Add(total)
	var lastErr error
	for time.Now().Before(deadline) {
		if err := pool.Ping(ctx); err == nil {
			return nil
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return fmt.Errorf("db not reachable after %v: %w", total, lastErr)
}

func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	switch level {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	h := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: lvl})
	return slog.New(h)
}
