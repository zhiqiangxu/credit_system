// Package workers runs periodic background jobs:
//   - idempotency-key reaper (deletes records past TTL so the table doesn't grow unboundedly)
//   - expired-purchase reaper (transitions pending purchases to `expired` after TTL)
//   - expired-reservation reaper (writes a `release` ledger entry + refunds balance)
//
// Each worker respects ctx.Done() and exits cleanly on shutdown signal. Errors
// during a tick are logged but do not stop the worker — transient DB errors
// should retry on the next interval.
package workers

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func mustUUIDv7() string {
	return uuid.Must(uuid.NewV7()).String()
}

// Config controls the periodic jobs. Zero values mean "use defaults".
type Config struct {
	IdempotencyTTL        time.Duration // delete idempotency_keys older than this
	IdempotencySweepEvery time.Duration // how often to sweep
	PurchaseExpiry        time.Duration // pending → expired after this
	PurchaseSweepEvery    time.Duration // how often to sweep
	ReservationSweepEvery time.Duration // how often to release expired holds
}

func (c *Config) withDefaults() {
	if c.IdempotencyTTL == 0 {
		c.IdempotencyTTL = 24 * time.Hour
	}
	if c.IdempotencySweepEvery == 0 {
		c.IdempotencySweepEvery = 15 * time.Minute
	}
	if c.PurchaseExpiry == 0 {
		c.PurchaseExpiry = 30 * time.Minute
	}
	if c.PurchaseSweepEvery == 0 {
		c.PurchaseSweepEvery = 1 * time.Minute
	}
	if c.ReservationSweepEvery == 0 {
		c.ReservationSweepEvery = 1 * time.Minute
	}
}

// Start launches all reaper goroutines. Returns a WaitGroup the caller MUST
// wait on (after cancelling ctx) before closing the DB pool — otherwise a
// reaper mid-query could race the pool close. main.go's signal handler
// cancels ctx on SIGTERM; main then `wg.Wait()`s before `pool.Close()`.
func Start(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger, cfg Config) *sync.WaitGroup {
	cfg.withDefaults()
	wg := &sync.WaitGroup{}
	wg.Add(3)
	go func() { defer wg.Done(); runIdempotencyReaper(ctx, pool, log, cfg) }()
	go func() { defer wg.Done(); runPurchaseExpiryReaper(ctx, pool, log, cfg) }()
	go func() { defer wg.Done(); runReservationReaper(ctx, pool, log, cfg) }()
	return wg
}

// ReapExpiredReservationsOnce is the test/admin entrypoint: a single
// reservation-reaper sweep. Equivalent to one tick of the background worker.
func ReapExpiredReservationsOnce(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) {
	tickReservationExpiry(ctx, pool, log)
}

func runIdempotencyReaper(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger, cfg Config) {
	t := time.NewTicker(cfg.IdempotencySweepEvery)
	defer t.Stop()
	tickIdempotency(ctx, pool, log, cfg.IdempotencyTTL) // run once at startup
	for {
		select {
		case <-ctx.Done():
			log.Info("idempotency reaper stopped")
			return
		case <-t.C:
			tickIdempotency(ctx, pool, log, cfg.IdempotencyTTL)
		}
	}
}

func tickIdempotency(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger, ttl time.Duration) {
	tag, err := pool.Exec(ctx,
		`DELETE FROM idempotency_keys WHERE created_at < now() - $1::interval`,
		ttl.String(),
	)
	if err != nil {
		log.Error("idempotency reap failed", "error", err)
		return
	}
	if n := tag.RowsAffected(); n > 0 {
		log.Info("idempotency keys reaped", "rows", n, "ttl", ttl.String())
	}
}

func runPurchaseExpiryReaper(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger, cfg Config) {
	t := time.NewTicker(cfg.PurchaseSweepEvery)
	defer t.Stop()
	tickPurchaseExpiry(ctx, pool, log, cfg.PurchaseExpiry)
	for {
		select {
		case <-ctx.Done():
			log.Info("purchase expiry reaper stopped")
			return
		case <-t.C:
			tickPurchaseExpiry(ctx, pool, log, cfg.PurchaseExpiry)
		}
	}
}

func tickPurchaseExpiry(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger, ttl time.Duration) {
	tag, err := pool.Exec(ctx,
		`UPDATE credit_purchases
		    SET status='expired', updated_at = now()
		  WHERE status='pending'
		    AND created_at < now() - $1::interval`,
		ttl.String(),
	)
	if err != nil {
		log.Error("purchase expiry sweep failed", "error", err)
		return
	}
	if n := tag.RowsAffected(); n > 0 {
		log.Info("purchases expired", "rows", n, "ttl", ttl.String())
	}
}

// runReservationReaper releases held credits back to user accounts when a
// reservation's `expires_at` has passed. For each expired row we write a
// `release`-type ledger entry (+max_credits), bump the account balance, and
// mark the reservation `expired`. Errors per-row are logged; one bad row
// doesn't stop the sweep.
func runReservationReaper(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger, cfg Config) {
	t := time.NewTicker(cfg.ReservationSweepEvery)
	defer t.Stop()
	tickReservationExpiry(ctx, pool, log)
	for {
		select {
		case <-ctx.Done():
			log.Info("reservation reaper stopped")
			return
		case <-t.C:
			tickReservationExpiry(ctx, pool, log)
		}
	}
}

func tickReservationExpiry(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) {
	// Pull a bounded batch of expired holds, release each in its own TX.
	rows, err := pool.Query(ctx, `
		SELECT id, user_id, max_credits
		  FROM credit_reservations
		 WHERE status = 'held' AND expires_at < now()
		 ORDER BY expires_at
		 LIMIT 100`)
	if err != nil {
		log.Error("reservation sweep query failed", "error", err)
		return
	}
	type row struct {
		id, userID string
		maxCredits int64
	}
	var batch []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.userID, &r.maxCredits); err != nil {
			log.Error("reservation sweep scan failed", "error", err)
			continue
		}
		batch = append(batch, r)
	}
	rows.Close()

	for _, r := range batch {
		if err := releaseExpired(ctx, pool, r.id, r.userID, r.maxCredits); err != nil {
			log.Error("reservation expire failed",
				"reservation_id", r.id, "error", err)
			continue
		}
		log.Info("reservation expired", "reservation_id", r.id, "refunded", r.maxCredits)
	}
}

// releaseExpired performs the same ledger movement as POST /credits/release
// would, but in a worker context. Each reservation gets its own TX so partial
// failures don't block other rows.
func releaseExpired(ctx context.Context, pool *pgxpool.Pool, reservationID, userID string, maxCredits int64) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Re-check under lock — another caller may have already released.
	var status string
	if err := tx.QueryRow(ctx,
		`SELECT status FROM credit_reservations WHERE id = $1 FOR UPDATE`, reservationID,
	).Scan(&status); err != nil {
		return fmt.Errorf("lock reservation: %w", err)
	}
	if status != "held" {
		return nil // someone else already released/settled — fine
	}

	var accountID string
	var balance int64
	if err := tx.QueryRow(ctx,
		`SELECT id, balance FROM credit_accounts WHERE user_id = $1 FOR UPDATE`, userID,
	).Scan(&accountID, &balance); err != nil {
		return fmt.Errorf("lock account: %w", err)
	}

	releaseEntryID := mustUUIDv7()
	newBalance := balance + maxCredits

	if _, err := tx.Exec(ctx, `
		INSERT INTO ledger_entries
			(id, user_id, account_id, amount, entry_type, reference_type, reference_id, balance_after, metadata)
		VALUES ($1, $2, $3, $4, 'release', 'reservation', $5, $6, '{"reason":"expired"}'::jsonb)`,
		releaseEntryID, userID, accountID, maxCredits, reservationID, newBalance,
	); err != nil {
		return fmt.Errorf("insert release ledger: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE credit_accounts SET balance = balance + $1, updated_at = now() WHERE id = $2`,
		maxCredits, accountID,
	); err != nil {
		return fmt.Errorf("update balance: %w", err)
	}

	// Cache a synthetic response so a client that later calls /credits/release
	// on this reservation gets a byte-identical replay (status='expired').
	cachedBody, _ := json.Marshal(map[string]any{
		"reservation_id": reservationID,
		"status":         "expired",
		"refunded":       maxCredits,
		"balance_after":  newBalance,
	})
	if _, err := tx.Exec(ctx, `
		UPDATE credit_reservations
		   SET status = 'expired',
		       settle_entry_id = $2,
		       response_status = $3,
		       response_body   = $4,
		       updated_at = now()
		 WHERE id = $1`,
		reservationID, releaseEntryID, int16(http.StatusOK), cachedBody,
	); err != nil {
		return fmt.Errorf("update reservation: %w", err)
	}

	return tx.Commit(ctx)
}
