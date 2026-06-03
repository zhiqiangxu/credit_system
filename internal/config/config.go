package config

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

// Config is the full runtime configuration, loaded from env vars at startup.
// Required values fail-fast on missing; optional values fall back to safe
// production defaults.
type Config struct {
	Env              string
	Port             string // public listener (signup + user-facing + webhook + healthz)
	InternalPort     string // internal listener (consume + healthz + dev/test fixtures)
	DatabaseURL      string
	GatewaySecret    string
	WebhookTolerance time.Duration
	LogLevel         string

	// pgxpool tuning
	PGMaxConns          int32
	PGMinConns          int32
	PGMaxConnLifetime   time.Duration
	PGMaxConnIdleTime   time.Duration
	PGHealthCheckPeriod time.Duration

	// HTTP server tuning
	HTTPReadHeaderTimeout time.Duration
	HTTPReadTimeout       time.Duration
	HTTPWriteTimeout      time.Duration
	HTTPIdleTimeout       time.Duration
	HTTPMaxHeaderBytes    int

	// Rate-limit knobs (per-user token bucket backed by LRU)
	RateLimitRPS      float64
	RateLimitBurst    int
	RateLimitCapacity int

	// Background worker tuning
	IdempotencyTTL        time.Duration
	IdempotencySweepEvery time.Duration
	PurchaseExpiry        time.Duration
	PurchaseSweepEvery    time.Duration

	// LLM reservation tuning
	ReservationDefaultTTL      time.Duration
	ReservationSweepEvery      time.Duration
}

func Load() (*Config, error) {
	c := &Config{
		Env:           getenv("ENV", "dev"),
		Port:          getenv("PORT", "8080"),
		InternalPort:  getenv("INTERNAL_PORT", "9090"),
		DatabaseURL:   os.Getenv("DATABASE_URL"),
		GatewaySecret: os.Getenv("GATEWAY_WEBHOOK_SECRET"),
		LogLevel:      getenv("LOG_LEVEL", "info"),
	}

	type field struct {
		name string
		dst  any
		def  string
	}
	parse := func(fs []field) error {
		for _, f := range fs {
			v := getenv(f.name, f.def)
			switch dst := f.dst.(type) {
			case *time.Duration:
				d, err := time.ParseDuration(v)
				if err != nil {
					return fmt.Errorf("%s: %w", f.name, err)
				}
				*dst = d
			case *int:
				n, err := strconv.Atoi(v)
				if err != nil {
					return fmt.Errorf("%s: %w", f.name, err)
				}
				*dst = n
			case *int32:
				n, err := strconv.Atoi(v)
				if err != nil {
					return fmt.Errorf("%s: %w", f.name, err)
				}
				*dst = int32(n)
			case *float64:
				n, err := strconv.ParseFloat(v, 64)
				if err != nil {
					return fmt.Errorf("%s: %w", f.name, err)
				}
				*dst = n
			}
		}
		return nil
	}

	if err := parse([]field{
		{"WEBHOOK_TIMESTAMP_TOLERANCE_SECONDS", &c.WebhookTolerance, "300s"},
		{"PG_MAX_CONNS", &c.PGMaxConns, "25"},
		{"PG_MIN_CONNS", &c.PGMinConns, "2"},
		{"PG_MAX_CONN_LIFETIME", &c.PGMaxConnLifetime, "30m"},
		{"PG_MAX_CONN_IDLE_TIME", &c.PGMaxConnIdleTime, "5m"},
		{"PG_HEALTH_CHECK_PERIOD", &c.PGHealthCheckPeriod, "1m"},
		{"HTTP_READ_HEADER_TIMEOUT", &c.HTTPReadHeaderTimeout, "5s"},
		{"HTTP_READ_TIMEOUT", &c.HTTPReadTimeout, "15s"},
		{"HTTP_WRITE_TIMEOUT", &c.HTTPWriteTimeout, "30s"},
		{"HTTP_IDLE_TIMEOUT", &c.HTTPIdleTimeout, "60s"},
		{"HTTP_MAX_HEADER_BYTES", &c.HTTPMaxHeaderBytes, "16384"},
		{"RATE_LIMIT_RPS", &c.RateLimitRPS, "20"},
		{"RATE_LIMIT_BURST", &c.RateLimitBurst, "40"},
		{"RATE_LIMIT_CAPACITY", &c.RateLimitCapacity, "100000"},
		{"IDEMPOTENCY_TTL", &c.IdempotencyTTL, "24h"},
		{"IDEMPOTENCY_SWEEP_EVERY", &c.IdempotencySweepEvery, "15m"},
		{"PURCHASE_EXPIRY", &c.PurchaseExpiry, "30m"},
		{"PURCHASE_SWEEP_EVERY", &c.PurchaseSweepEvery, "1m"},
		{"RESERVATION_DEFAULT_TTL", &c.ReservationDefaultTTL, "30m"},
		{"RESERVATION_SWEEP_EVERY", &c.ReservationSweepEvery, "1m"},
	}); err != nil {
		return nil, err
	}

	// WEBHOOK_TIMESTAMP_TOLERANCE_SECONDS backward-compatibility: if the env
	// var is bare seconds (no unit), interpret as seconds.
	if raw := os.Getenv("WEBHOOK_TIMESTAMP_TOLERANCE_SECONDS"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			c.WebhookTolerance = time.Duration(n) * time.Second
		}
	}

	if c.DatabaseURL == "" {
		return nil, fmt.Errorf("DATABASE_URL is required")
	}
	if c.GatewaySecret == "" {
		return nil, fmt.Errorf("GATEWAY_WEBHOOK_SECRET is required")
	}
	return c, nil
}

func (c *Config) IsProduction() bool { return c.Env == "production" }

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
