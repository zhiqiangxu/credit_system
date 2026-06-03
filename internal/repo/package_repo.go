package repo

import (
	"context"

	"github.com/credit-system/mvp/internal/domain"
)

type PackageRepo struct{}

func (r *PackageRepo) ListActive(ctx context.Context, db DBTX) ([]domain.CreditPackage, error) {
	const q = `
		SELECT id, name, credits, price_cents, currency, active
		  FROM credit_packages
		 WHERE active = TRUE
		 ORDER BY price_cents
	`
	rows, err := db.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.CreditPackage
	for rows.Next() {
		var p domain.CreditPackage
		if err := rows.Scan(&p.ID, &p.Name, &p.Credits, &p.PriceCents, &p.Currency, &p.Active); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (r *PackageRepo) GetByID(ctx context.Context, db DBTX, id string) (domain.CreditPackage, error) {
	const q = `
		SELECT id, name, credits, price_cents, currency, active
		  FROM credit_packages
		 WHERE id = $1
	`
	var p domain.CreditPackage
	if err := db.QueryRow(ctx, q, id).Scan(&p.ID, &p.Name, &p.Credits, &p.PriceCents, &p.Currency, &p.Active); err != nil {
		return domain.CreditPackage{}, err
	}
	return p, nil
}
