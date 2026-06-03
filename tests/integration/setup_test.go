package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/credit-system/mvp/internal/api"
	"github.com/credit-system/mvp/internal/api/handler"
	"github.com/credit-system/mvp/internal/domain"
	"github.com/credit-system/mvp/internal/gateway/mock"
	"github.com/credit-system/mvp/internal/repo"
	"github.com/credit-system/mvp/internal/service"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

const testWebhookSecret = "test-webhook-secret"

const (
	pkgStarterID = "00000000-0000-0000-0000-000000000101" // 100 credits
	pkgProID     = "00000000-0000-0000-0000-000000000102" // 1000 credits
)

// One shared Postgres container + two http servers (mirroring production's
// public/internal split) per test package. Per-test isolation is via
// truncating data tables in t.Cleanup.
var (
	sharedPool       *pgxpool.Pool
	sharedRepos      *repo.Repos
	sharedPublicSrv  *httptest.Server
	sharedInternalSrv *httptest.Server
	sharedGw         *mock.Mock
	sharedTeardown   func()
)

// pathOnPublic returns true only for endpoints that MUST be reachable from
// outside our trust boundary — webhook (from payment gateway) and healthz
// (LB probe). Everything else is internal.
func pathOnPublic(path string) bool {
	switch path {
	case "/webhooks/payment-gateway", "/healthz":
		return true
	default:
		return false
	}
}

// ---- Reservation helpers ----

func (e *testEnv) reserve(userID, reqID, svc string, maxCredits int64, ttlSeconds int) respShape {
	body := fmt.Sprintf(`{"request_id":%q,"service":%q,"max_credits":%d,"ttl_seconds":%d}`,
		reqID, svc, maxCredits, ttlSeconds)
	return e.httpDo("POST", "/credits/reserve",
		map[string]string{domain.HeaderUserID: userID},
		[]byte(body))
}

func (e *testEnv) settle(userID, reservationID string, actualCredits int64) respShape {
	body := fmt.Sprintf(`{"reservation_id":%q,"actual_credits":%d}`, reservationID, actualCredits)
	return e.httpDo("POST", "/credits/settle",
		map[string]string{domain.HeaderUserID: userID},
		[]byte(body))
}

func (e *testEnv) releaseReservation(userID, reservationID, reason string) respShape {
	body := fmt.Sprintf(`{"reservation_id":%q,"reason":%q}`, reservationID, reason)
	return e.httpDo("POST", "/credits/release",
		map[string]string{domain.HeaderUserID: userID},
		[]byte(body))
}

type testEnv struct {
	t        *testing.T
	pool     *pgxpool.Pool
	repos    *repo.Repos
	public   *httptest.Server
	internal *httptest.Server
	gw       *mock.Mock
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	if sharedPool == nil {
		t.Fatal("shared env not initialized — did TestMain run?")
	}
	e := &testEnv{
		t: t, pool: sharedPool, repos: sharedRepos,
		public: sharedPublicSrv, internal: sharedInternalSrv, gw: sharedGw,
	}
	t.Cleanup(func() { e.cleanTables() })
	return e
}

// TestMain owns the shared Postgres + server lifecycle. If bootstrap fails the
// process exits non-zero before any test runs.
func TestMain(m *testing.M) {
	code := func() int {
		if err := bootstrap(); err != nil {
			fmt.Fprintln(os.Stderr, "bootstrap:", err)
			return 1
		}
		defer sharedTeardown()
		return m.Run()
	}()
	os.Exit(code)
}

func bootstrap() error {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	pgC, err := tcpostgres.Run(ctx,
		"postgres:18-alpine",
		tcpostgres.WithDatabase("credit"),
		tcpostgres.WithUsername("credit"),
		tcpostgres.WithPassword("credit"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).WithStartupTimeout(60*time.Second)),
	)
	if err != nil {
		return fmt.Errorf("start postgres: %w", err)
	}
	connStr, err := pgC.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		_ = pgC.Terminate(context.Background())
		return fmt.Errorf("conn string: %w", err)
	}

	pool, err := pgxpool.New(ctx, connStr)
	if err != nil {
		_ = pgC.Terminate(context.Background())
		return fmt.Errorf("pool: %w", err)
	}
	if err := applyMigration(ctx, pool); err != nil {
		pool.Close()
		_ = pgC.Terminate(context.Background())
		return fmt.Errorf("migrate: %w", err)
	}

	repos := repo.New(pool)
	gw := mock.New()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	purchaseSvc := service.NewPurchase(repos, gw)
	webhookSvc := service.NewWebhook(repos, []byte(testWebhookSecret), 5*time.Minute, log)
	creditSvc := service.NewCredit(repos)
	signupSvc := service.NewSignup(repos)
	reservationSvc := service.NewReservation(repos, 30*time.Minute)

	// Start the public listener first so we can pass its URL to the test
	// gateway handler that will fire webhooks back at it.
	publicDeps := api.Deps{
		Repos:         repos,
		UsersH:        handler.NewUsers(),
		SignupH:       handler.NewSignup(signupSvc),
		PurchasesH:    handler.NewPurchases(purchaseSvc),
		CreditsH:      handler.NewCredits(creditSvc),
		ReservationsH: handler.NewReservations(reservationSvc),
		WebhooksH:     handler.NewWebhooks(webhookSvc),
		Log:           log,
	}
	publicSrv := httptest.NewServer(api.NewPublicRouter(publicDeps))

	internalDeps := publicDeps
	internalDeps.TestGatewayH = handler.NewTestGateway(gw, []byte(testWebhookSecret), publicSrv.URL)
	internalSrv := httptest.NewServer(api.NewInternalRouter(internalDeps))

	sharedPool = pool
	sharedRepos = repos
	sharedPublicSrv = publicSrv
	sharedInternalSrv = internalSrv
	sharedGw = gw
	sharedTeardown = func() {
		publicSrv.Close()
		internalSrv.Close()
		pool.Close()
		_ = pgC.Terminate(context.Background())
	}
	return nil
}

func applyMigration(ctx context.Context, pool *pgxpool.Pool) error {
	_, thisFile, _, _ := runtime.Caller(0)
	root := filepath.Join(filepath.Dir(thisFile), "..", "..")
	b, err := os.ReadFile(filepath.Join(root, "migrations", "0001_init.up.sql"))
	if err != nil {
		return fmt.Errorf("read migration: %w", err)
	}
	_, err = pool.Exec(ctx, string(b))
	return err
}

func (e *testEnv) cleanTables() {
	const sql = `
		TRUNCATE TABLE
		  payment_gateway_attempts,
		  payment_events,
		  service_consumption_requests,
		  idempotency_keys,
		  credit_reservations,
		  ledger_entries,
		  credit_purchases,
		  credit_accounts,
		  users
		RESTART IDENTITY CASCADE
	`
	if _, err := e.pool.Exec(context.Background(), sql); err != nil {
		e.t.Fatalf("clean tables: %v", err)
	}
	// Also clear the mock gateway's in-memory caches — they'd otherwise
	// accumulate one entry per purchase across all tests in the session.
	e.gw.Reset()
}

// ---- HTTP helpers ----

type respShape struct {
	Status  int
	Body    []byte
	Headers http.Header
}

func (e *testEnv) httpDo(method, path string, headers map[string]string, body []byte) respShape {
	var rd io.Reader
	if body != nil {
		rd = strings.NewReader(string(body))
	}
	// Route to the appropriate listener — mirrors production's port split.
	base := e.public.URL
	if !pathOnPublic(path) {
		base = e.internal.URL
	}
	req, err := http.NewRequest(method, base+path, rd)
	if err != nil {
		e.t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(resp.Body)
	return respShape{Status: resp.StatusCode, Body: rb, Headers: resp.Header}
}

// signUp registers a user via POST /signup. Returns the resulting respShape
// so callers can assert on status (201 first time, 409 on duplicate).
// Tests that need a user but don't care about signup status use mustSignUp.
func (e *testEnv) signUp(externalID string) respShape {
	body := fmt.Sprintf(`{"external_id":%q}`, externalID)
	return e.httpDo("POST", "/signup", nil, []byte(body))
}

// mustSignUp signs up a user and asserts 201. Convenient for test setup
// where signup itself isn't under test.
func (e *testEnv) mustSignUp(externalID string) {
	r := e.signUp(externalID)
	if r.Status != http.StatusCreated {
		e.t.Fatalf("signup %q: status=%d body=%s", externalID, r.Status, r.Body)
	}
}

func (e *testEnv) createPurchase(userID, idemKey, packageID string) respShape {
	return e.httpDo("POST", "/credit-purchases",
		map[string]string{
			domain.HeaderUserID:         userID,
			domain.HeaderIdempotencyKey: idemKey,
		},
		[]byte(fmt.Sprintf(`{"credit_package_id":%q}`, packageID)),
	)
}

func (e *testEnv) fireWebhook(paymentID, eventType, eventID string) respShape {
	body := fmt.Sprintf(`{"payment_id":%q,"event_type":%q,"event_id":%q}`, paymentID, eventType, eventID)
	r := e.httpDo("POST", "/test/gateway/fire-webhook", nil, []byte(body))
	if r.Status == http.StatusOK {
		var f struct {
			UpstreamStatus int `json:"upstream_status"`
		}
		if err := json.Unmarshal(r.Body, &f); err == nil && f.UpstreamStatus != 0 && f.UpstreamStatus != http.StatusOK {
			// Surface the upstream failure so the assertion message is useful.
			e.t.Logf("fire-webhook upstream_status=%d body=%s", f.UpstreamStatus, r.Body)
		}
	}
	return r
}

func (e *testEnv) consume(userID, reqID, svc string, credits int64) respShape {
	body := fmt.Sprintf(`{"request_id":%q,"service":%q,"credits":%d}`, reqID, svc, credits)
	return e.httpDo("POST", "/credits/consume",
		map[string]string{domain.HeaderUserID: userID},
		[]byte(body))
}

func (e *testEnv) balance(userID string) int64 {
	r := e.httpDo("GET", "/credits/balance",
		map[string]string{domain.HeaderUserID: userID}, nil)
	if r.Status != http.StatusOK {
		e.t.Fatalf("balance: status=%d body=%s", r.Status, r.Body)
	}
	var b struct {
		Balance int64 `json:"balance"`
	}
	if err := json.Unmarshal(r.Body, &b); err != nil {
		e.t.Fatalf("parse balance body %s: %v", r.Body, err)
	}
	return b.Balance
}

// ---- Direct DB helpers ----

// seedBalance signs up the user (if not already), then inserts a test-seed
// adjustment ledger entry to credit the account. Used by tests that need a
// pre-funded balance without going through the purchase + webhook flow.
func (e *testEnv) seedBalance(externalID string, credits int64) {
	// Ensure the user exists via the production signup path.
	r := e.signUp(externalID)
	if r.Status != http.StatusCreated && r.Status != http.StatusConflict {
		e.t.Fatalf("seedBalance signup %q: status=%d body=%s", externalID, r.Status, r.Body)
	}
	ctx := context.Background()
	u, err := e.repos.Users.GetByExternalID(ctx, e.pool, externalID)
	if err != nil {
		e.t.Fatalf("get user %q: %v", externalID, err)
	}
	acct, err := e.repos.Accounts.GetByUser(ctx, e.pool, u.ID)
	if err != nil {
		e.t.Fatalf("get account for %q: %v", externalID, err)
	}
	if credits == 0 {
		return
	}
	if err := e.repos.WithTx(ctx, func(tx pgx.Tx) error {
		_, err := e.repos.Ledger.Insert(ctx, tx, repo.InsertLedgerParams{
			UserID:        acct.UserID,
			AccountID:     acct.ID,
			Amount:        credits,
			EntryType:     domain.LedgerAdjustment,
			ReferenceType: "test_seed",
			ReferenceID:   acct.ID,
			BalanceAfter:  acct.Balance + credits,
		})
		if err != nil {
			return err
		}
		return e.repos.Accounts.AddBalance(ctx, tx, acct.ID, credits)
	}); err != nil {
		e.t.Fatalf("seed balance: %v", err)
	}
}

func (e *testEnv) countRows(table, whereClause string, args ...any) int {
	q := "SELECT COUNT(*) FROM " + table
	if whereClause != "" {
		q += " WHERE " + whereClause
	}
	var n int
	if err := e.pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		e.t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func (e *testEnv) ledgerSum(externalID string) int64 {
	const q = `
		SELECT COALESCE(SUM(amount), 0)
		  FROM ledger_entries
		 WHERE user_id = (SELECT id FROM users WHERE external_id = $1)
	`
	var sum int64
	if err := e.pool.QueryRow(context.Background(), q, externalID).Scan(&sum); err != nil {
		e.t.Fatalf("sum: %v", err)
	}
	return sum
}

func (e *testEnv) minBalanceAfter(externalID string) int64 {
	const q = `
		SELECT COALESCE(MIN(balance_after), 0)
		  FROM ledger_entries
		 WHERE user_id = (SELECT id FROM users WHERE external_id = $1)
	`
	var v int64
	if err := e.pool.QueryRow(context.Background(), q, externalID).Scan(&v); err != nil {
		e.t.Fatalf("min: %v", err)
	}
	return v
}

func (e *testEnv) accountBalance(externalID string) int64 {
	const q = `
		SELECT balance FROM credit_accounts
		 WHERE user_id = (SELECT id FROM users WHERE external_id = $1)
	`
	var b int64
	if err := e.pool.QueryRow(context.Background(), q, externalID).Scan(&b); err != nil {
		e.t.Fatalf("acct balance: %v", err)
	}
	return b
}
