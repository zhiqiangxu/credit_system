package repo

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DBTX is implemented by both *pgxpool.Pool and pgx.Tx, so every repo method
// works inside or outside a transaction.
type DBTX interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Repos bundles all repository types behind a single pool. The pool is kept
// public so services can run read queries directly outside a TX.
type Repos struct {
	Pool         *pgxpool.Pool
	Users        *UserRepo
	Accounts     *AccountRepo
	Ledger       *LedgerRepo
	Purchases    *PurchaseRepo
	Events       *EventRepo
	Idempotency  *IdempotencyRepo
	Consumption  *ConsumptionRepo
	Attempts     *AttemptRepo
	Packages     *PackageRepo
	Reservations *ReservationRepo
}

func New(pool *pgxpool.Pool) *Repos {
	return &Repos{
		Pool:         pool,
		Users:        &UserRepo{},
		Accounts:     &AccountRepo{},
		Ledger:       &LedgerRepo{},
		Purchases:    &PurchaseRepo{},
		Events:       &EventRepo{},
		Idempotency:  &IdempotencyRepo{},
		Consumption:  &ConsumptionRepo{},
		Attempts:     &AttemptRepo{},
		Packages:     &PackageRepo{},
		Reservations: &ReservationRepo{},
	}
}

// WithTx runs fn inside a READ COMMITTED transaction. Commits on nil return;
// rolls back on error or panic. Service-layer code is the only thing that
// should call this — repos themselves accept a DBTX and never start TXs.
func (r *Repos) WithTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	tx, err := r.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback(ctx)
			panic(p)
		}
	}()
	if err := fn(tx); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

