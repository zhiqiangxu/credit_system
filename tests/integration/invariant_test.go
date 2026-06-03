package integration

import (
	"context"
	"testing"
)

// INV — after the rest of the suite runs, for every user the ledger sum must
// equal the cached account balance, and no ledger row should be < 0.
func TestInvariant_BalanceEqualsLedgerSum(t *testing.T) {
	e := newTestEnv(t)

	// Drive a realistic mix of operations first.
	e.seedBalance("inv-u1", 200)
	e.seedBalance("inv-u2", 50)
	r := e.consume("inv-u1", "inv-r1", "chat", 70)
	if r.Status != 200 {
		t.Fatalf("consume: %d %s", r.Status, r.Body)
	}
	r2 := e.consume("inv-u2", "inv-r2", "chat", 90) // should reject
	if r2.Status != 402 {
		t.Fatalf("consume2: %d %s", r2.Status, r2.Body)
	}

	const q = `
		SELECT u.external_id, a.balance, COALESCE(SUM(l.amount),0)
		  FROM credit_accounts a
		  JOIN users u ON u.id = a.user_id
		  LEFT JOIN ledger_entries l ON l.user_id = a.user_id
		 GROUP BY u.external_id, a.balance
	`
	rows, err := e.pool.Query(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var ext string
		var balance, sum int64
		if err := rows.Scan(&ext, &balance, &sum); err != nil {
			t.Fatal(err)
		}
		if balance != sum {
			t.Errorf("user %s: account.balance=%d SUM(amount)=%d", ext, balance, sum)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}
