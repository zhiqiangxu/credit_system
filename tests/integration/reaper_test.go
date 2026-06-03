package integration

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/credit-system/mvp/internal/workers"
)

// H3: end-to-end test of the reservation reaper. We seed a reservation, push
// expires_at into the past, run a single reaper tick, then assert: balance
// fully refunded, ledger has a release entry, reservation row is 'expired',
// and a subsequent client-side release replays the synthetic cached body.
func TestReaper_ReleasesExpiredReservation(t *testing.T) {
	e := newTestEnv(t)
	const user = "u-reaper"
	e.seedBalance(user, 100)

	rr := e.reserve(user, "req-reap", "llm", 70, 0)
	rid := parseReserveID(t, rr.Body)

	if b := e.balance(user); b != 30 {
		t.Fatalf("after reserve, balance should be 30 (100-70); got %d", b)
	}

	// Force expiry.
	if _, err := e.pool.Exec(context.Background(),
		`UPDATE credit_reservations SET expires_at = now() - interval '1 second' WHERE id = $1`, rid,
	); err != nil {
		t.Fatal(err)
	}

	// Run a single reaper tick.
	workers.ReapExpiredReservationsOnce(
		context.Background(), e.pool,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)

	// Balance refunded.
	if b := e.balance(user); b != 100 {
		t.Fatalf("after reaper, balance should be 100, got %d", b)
	}

	// Ledger has a release entry.
	rows := e.countRows("ledger_entries",
		"entry_type='release' AND reference_id=$1", rid)
	if rows != 1 {
		t.Fatalf("expected 1 release ledger entry for %s, got %d", rid, rows)
	}

	// Reservation status flipped to 'expired'.
	var status string
	if err := e.pool.QueryRow(context.Background(),
		`SELECT status FROM credit_reservations WHERE id=$1`, rid,
	).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "expired" {
		t.Fatalf("expected status='expired', got %q", status)
	}

	// Client release on the already-expired reservation should replay the
	// reaper-cached body (status='expired'), not write a second ledger entry.
	r := e.releaseReservation(user, rid, "")
	if r.Status != http.StatusOK {
		t.Fatalf("post-reaper release: %d %s", r.Status, r.Body)
	}
	if r.Headers.Get("Idempotent-Replayed") != "true" {
		t.Fatal("post-reaper release must replay")
	}
	// Still 1 release entry (no double refund).
	rows = e.countRows("ledger_entries", "entry_type='release' AND reference_id=$1", rid)
	if rows != 1 {
		t.Fatalf("post-reaper release wrote a duplicate ledger entry: %d", rows)
	}
	if b := e.balance(user); b != 100 {
		t.Fatalf("post-reaper release double-refunded; balance %d", b)
	}
}
