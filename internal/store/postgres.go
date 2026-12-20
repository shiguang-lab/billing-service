package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "github.com/lib/pq"
	"github.com/shiguanglab/billing-service/internal/domain"
	"github.com/shiguanglab/billing-service/migrations"
)

// PostgresStore persists billing plans, orders, subscriptions, device seats, and webhook idempotency in PostgreSQL.
type PostgresStore struct {
	db *sql.DB
}

// NewPostgresStore connects to PostgreSQL, runs embedded schema migrations, and seeds DefaultPlans.
func NewPostgresStore(ctx context.Context, dsn string) (*PostgresStore, error) {
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(16)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(30 * time.Minute)

	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	if _, err := db.ExecContext(ctx, migrations.InitSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("run migrations: %w", err)
	}
	if _, err := db.ExecContext(ctx, migrations.TrialSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("run trial migrations: %w", err)
	}
	s := &PostgresStore{db: db}
	if err := s.seedDefaultPlans(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("seed default plans: %w", err)
	}
	return s, nil
}

// Close closes the underlying database pool.
func (s *PostgresStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *PostgresStore) seedDefaultPlans(ctx context.Context) error {
	const q = `
INSERT INTO plans (id, product_id, tier, name, billing_cycle, price_cents, currency, duration_days, max_devices, active)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
ON CONFLICT (id) DO UPDATE SET
  product_id = EXCLUDED.product_id,
  tier = EXCLUDED.tier,
  name = EXCLUDED.name,
  billing_cycle = EXCLUDED.billing_cycle,
  price_cents = EXCLUDED.price_cents,
  currency = EXCLUDED.currency,
  duration_days = EXCLUDED.duration_days,
  max_devices = EXCLUDED.max_devices,
  active = EXCLUDED.active;`
	for _, p := range domain.DefaultPlans() {
		if _, err := s.db.ExecContext(ctx, q,
			p.ID, p.ProductID, string(p.Tier), p.Name, p.BillingCycle,
			p.PriceCents, p.Currency, p.DurationDays, p.MaxDevices, p.Active,
		); err != nil {
			return err
		}
	}
	return nil
}

func (s *PostgresStore) ListPlans(ctx context.Context, productID string) ([]domain.Plan, error) {
	q := `
SELECT id, product_id, tier, name, billing_cycle, price_cents, currency, duration_days, max_devices, active
FROM plans
WHERE active = TRUE`
	var args []any
	if productID != "" {
		q += ` AND product_id = $1`
		args = append(args, productID)
	}
	q += ` ORDER BY price_cents ASC;`

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.Plan
	for rows.Next() {
		var p domain.Plan
		var tier string
		if err := rows.Scan(&p.ID, &p.ProductID, &tier, &p.Name, &p.BillingCycle, &p.PriceCents, &p.Currency, &p.DurationDays, &p.MaxDevices, &p.Active); err != nil {
			return nil, err
		}
		p.Tier = domain.Tier(tier)
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *PostgresStore) GetPlan(ctx context.Context, planID string) (domain.Plan, error) {
	const q = `
SELECT id, product_id, tier, name, billing_cycle, price_cents, currency, duration_days, max_devices, active
FROM plans
WHERE id = $1;`
	var p domain.Plan
	var tier string
	err := s.db.QueryRowContext(ctx, q, planID).Scan(
		&p.ID, &p.ProductID, &tier, &p.Name, &p.BillingCycle, &p.PriceCents, &p.Currency, &p.DurationDays, &p.MaxDevices, &p.Active,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Plan{}, ErrNotFound
	}
	if err != nil {
		return domain.Plan{}, err
	}
	p.Tier = domain.Tier(tier)
	return p, nil
}

func (s *PostgresStore) CreateOrder(ctx context.Context, order domain.Order) error {
	const q = `
INSERT INTO orders (id, subject, product_id, plan_id, amount_cents, currency, provider, provider_txn_id, status, expires_at, paid_at, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13);`
	_, err := s.db.ExecContext(ctx, q,
		order.ID, order.Subject, order.ProductID, order.PlanID, order.AmountCents,
		order.Currency, order.Provider, nullString(order.ProviderTxnID), string(order.Status),
		order.ExpiresAt, order.PaidAt, order.CreatedAt, order.UpdatedAt,
	)
	return err
}

func (s *PostgresStore) GetOrder(ctx context.Context, orderID string) (domain.Order, error) {
	const q = `
SELECT id, subject, product_id, plan_id, amount_cents, currency, provider, COALESCE(provider_txn_id, ''), status, expires_at, paid_at, created_at, updated_at
FROM orders
WHERE id = $1;`
	var o domain.Order
	var status string
	var paidAt sql.NullTime
	err := s.db.QueryRowContext(ctx, q, orderID).Scan(
		&o.ID, &o.Subject, &o.ProductID, &o.PlanID, &o.AmountCents, &o.Currency,
		&o.Provider, &o.ProviderTxnID, &status, &o.ExpiresAt, &paidAt, &o.CreatedAt, &o.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Order{}, ErrNotFound
	}
	if err != nil {
		return domain.Order{}, err
	}
	o.Status = domain.OrderStatus(status)
	if paidAt.Valid {
		t := paidAt.Time
		o.PaidAt = &t
	}
	return o, nil
}

func (s *PostgresStore) MarkOrderPaidAndActivateSubscription(
	ctx context.Context,
	provider, eventID, orderID, providerTxnID string,
	now time.Time,
	plan domain.Plan,
) (domain.Order, domain.Subscription, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Order{}, domain.Subscription{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var seen int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM webhook_events WHERE provider = $1 AND event_id = $2;`, provider, eventID).Scan(&seen)
	if err == nil {
		order, _ := s.GetOrder(ctx, orderID)
		sub, _ := s.GetSubscription(ctx, order.Subject, order.ProductID)
		return order, sub, ErrAlreadyProcessed
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return domain.Order{}, domain.Subscription{}, err
	}

	var o domain.Order
	var status string
	var paidAt sql.NullTime
	err = tx.QueryRowContext(ctx, `
SELECT id, subject, product_id, plan_id, amount_cents, currency, provider, COALESCE(provider_txn_id, ''), status, expires_at, paid_at, created_at, updated_at
FROM orders WHERE id = $1 FOR UPDATE;`, orderID).Scan(
		&o.ID, &o.Subject, &o.ProductID, &o.PlanID, &o.AmountCents, &o.Currency,
		&o.Provider, &o.ProviderTxnID, &status, &o.ExpiresAt, &paidAt, &o.CreatedAt, &o.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Order{}, domain.Subscription{}, ErrNotFound
	}
	if err != nil {
		return domain.Order{}, domain.Subscription{}, err
	}
	o.Status = domain.OrderStatus(status)
	if o.Status == domain.OrderPaid {
		sub, _ := s.GetSubscription(ctx, o.Subject, o.ProductID)
		return o, sub, ErrAlreadyProcessed
	}

	if _, err := tx.ExecContext(ctx, `
UPDATE orders
SET status = 'paid', provider_txn_id = $1, paid_at = $2, updated_at = $2
WHERE id = $3;`, nullString(providerTxnID), now, orderID); err != nil {
		return domain.Order{}, domain.Subscription{}, err
	}
	o.Status = domain.OrderPaid
	o.ProviderTxnID = providerTxnID
	o.PaidAt = &now
	o.UpdatedAt = now

	if _, err := tx.ExecContext(ctx, `
INSERT INTO webhook_events (provider, event_id, order_id, processed_at)
VALUES ($1, $2, $3, $4);`, provider, eventID, orderID, now); err != nil {
		return domain.Order{}, domain.Subscription{}, err
	}

	start := now
	baseExp := now
	var curTier, curStatus string
	var curStarted, curExp time.Time
	err = tx.QueryRowContext(ctx, `
SELECT tier, status, started_at, expires_at
FROM subscriptions
WHERE subject = $1 AND product_id = $2
FOR UPDATE;`, o.Subject, plan.ProductID).Scan(&curTier, &curStatus, &curStarted, &curExp)
	if err == nil && curStatus == string(domain.SubActive) && curExp.After(now) && curTier == string(plan.Tier) {
		start = curStarted
		baseExp = curExp
	}

	sub := domain.Subscription{
		ID:          fmt.Sprintf("sub_%s_%s", o.Subject, plan.ProductID),
		Subject:     o.Subject,
		ProductID:   plan.ProductID,
		Tier:        plan.Tier,
		Status:      domain.SubActive,
		MaxDevices:  plan.MaxDevices,
		StartedAt:   start,
		ExpiresAt:   baseExp.Add(time.Duration(plan.DurationDays) * 24 * time.Hour),
		LastOrderID: o.ID,
		UpdatedAt:   now,
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO subscriptions (id, subject, product_id, tier, status, max_devices, started_at, expires_at, last_order_id, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
ON CONFLICT (subject, product_id) DO UPDATE SET
  tier = EXCLUDED.tier,
  status = EXCLUDED.status,
  max_devices = EXCLUDED.max_devices,
  started_at = EXCLUDED.started_at,
  expires_at = EXCLUDED.expires_at,
  last_order_id = EXCLUDED.last_order_id,
  updated_at = EXCLUDED.updated_at;`,
		sub.ID, sub.Subject, sub.ProductID, string(sub.Tier), string(sub.Status),
		sub.MaxDevices, sub.StartedAt, sub.ExpiresAt, sub.LastOrderID, sub.UpdatedAt,
	); err != nil {
		return domain.Order{}, domain.Subscription{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.Order{}, domain.Subscription{}, err
	}
	return o, sub, nil
}

func (s *PostgresStore) GetSubscription(ctx context.Context, subject, productID string) (domain.Subscription, error) {
	const q = `
SELECT id, subject, product_id, tier, status, max_devices, started_at, expires_at, COALESCE(last_order_id, ''), updated_at
FROM subscriptions
WHERE subject = $1 AND product_id = $2;`
	var sub domain.Subscription
	var tier, status string
	err := s.db.QueryRowContext(ctx, q, subject, productID).Scan(
		&sub.ID, &sub.Subject, &sub.ProductID, &tier, &status,
		&sub.MaxDevices, &sub.StartedAt, &sub.ExpiresAt, &sub.LastOrderID, &sub.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Subscription{}, ErrNotFound
	}
	if err != nil {
		return domain.Subscription{}, err
	}
	sub.Tier = domain.Tier(tier)
	sub.Status = domain.SubscriptionStatus(status)
	return sub, nil
}

func scanTrial(scanner interface{ Scan(dest ...any) error }) (domain.TrialGrant, error) {
	var t domain.TrialGrant
	var ended sql.NullTime
	err := scanner.Scan(
		&t.ID, &t.ProductID, &t.Subject, &t.DeviceID, &t.DeviceName, &t.Platform,
		&t.Status, &t.StartedAt, &t.ExpiresAt, &ended, &t.UpdatedAt,
	)
	if err != nil {
		return domain.TrialGrant{}, err
	}
	if ended.Valid {
		ts := ended.Time
		t.EndedAt = &ts
	}
	return t, nil
}

func (s *PostgresStore) GetTrialBySubject(ctx context.Context, productID, subject string) (domain.TrialGrant, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT id, product_id, subject, device_id, device_name, platform, status, started_at, expires_at, ended_at, updated_at
FROM trial_grants
WHERE product_id = $1 AND subject = $2;`, productID, subject)
	t, err := scanTrial(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.TrialGrant{}, ErrNotFound
	}
	return t, err
}

func (s *PostgresStore) GetTrialByDevice(ctx context.Context, productID, deviceID string) (domain.TrialGrant, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT id, product_id, subject, device_id, device_name, platform, status, started_at, expires_at, ended_at, updated_at
FROM trial_grants
WHERE product_id = $1 AND device_id = $2;`, productID, deviceID)
	t, err := scanTrial(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.TrialGrant{}, ErrNotFound
	}
	return t, err
}

func (s *PostgresStore) CreateTrial(ctx context.Context, grant domain.TrialGrant) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO trial_grants (id, product_id, subject, device_id, device_name, platform, status, started_at, expires_at, ended_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11);`,
		grant.ID, grant.ProductID, grant.Subject, grant.DeviceID, grant.DeviceName, grant.Platform,
		grant.Status, grant.StartedAt, grant.ExpiresAt, grant.EndedAt, grant.UpdatedAt,
	)
	if err != nil && strings.Contains(err.Error(), "duplicate key") {
		return ErrConflict
	}
	return err
}

func (s *PostgresStore) EndTrial(ctx context.Context, productID, subject, status string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE trial_grants
SET status = $1, ended_at = $2, updated_at = $2
WHERE product_id = $3 AND subject = $4 AND status = 'active';`,
		status, now, productID, subject)
	return err
}

func (s *PostgresStore) ExpireTrials(ctx context.Context, now time.Time, limit int) (int, error) {
	if limit <= 0 {
		limit = 200
	}
	res, err := s.db.ExecContext(ctx, `
UPDATE trial_grants
SET status = 'expired', ended_at = $1, updated_at = $1
WHERE id IN (
  SELECT id FROM trial_grants
  WHERE status = 'active' AND expires_at <= $1
  ORDER BY expires_at ASC
  FOR UPDATE SKIP LOCKED
  LIMIT $2
);`, now, limit)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func (s *PostgresStore) RecordPaidDevice(ctx context.Context, productID, deviceID, subject string, now time.Time) error {
	if strings.TrimSpace(deviceID) == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO paid_device_uses (product_id, device_id, subject, first_seen_at)
VALUES ($1, $2, $3, $4)
ON CONFLICT (product_id, device_id) DO NOTHING;`, productID, deviceID, subject, now)
	return err
}

func (s *PostgresStore) DeviceUsedPaid(ctx context.Context, productID, deviceID string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
SELECT 1 FROM paid_device_uses WHERE product_id = $1 AND device_id = $2;`, productID, deviceID).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *PostgresStore) UpsertDeviceSeat(ctx context.Context, seat domain.DeviceSeat, maxDevices int) ([]domain.DeviceSeat, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
INSERT INTO device_seats (subject, product_id, device_id, device_name, platform, last_seen_at, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (subject, product_id, device_id) DO UPDATE SET
  device_name = EXCLUDED.device_name,
  platform = EXCLUDED.platform,
  last_seen_at = EXCLUDED.last_seen_at;`,
		seat.Subject, seat.ProductID, seat.DeviceID, seat.DeviceName, seat.Platform, seat.LastSeenAt, seat.CreatedAt,
	); err != nil {
		return nil, err
	}

	if maxDevices > 0 {
		if _, err := tx.ExecContext(ctx, `
DELETE FROM device_seats
WHERE subject = $1 AND product_id = $2
  AND device_id IN (
    SELECT device_id FROM device_seats
    WHERE subject = $1 AND product_id = $2
    ORDER BY last_seen_at DESC
    OFFSET $3
  );`, seat.Subject, seat.ProductID, maxDevices); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.ListDeviceSeats(ctx, seat.Subject, seat.ProductID)
}

func (s *PostgresStore) ListDeviceSeats(ctx context.Context, subject, productID string) ([]domain.DeviceSeat, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT subject, product_id, device_id, device_name, platform, last_seen_at, created_at
FROM device_seats
WHERE subject = $1 AND product_id = $2
ORDER BY last_seen_at DESC;`, subject, productID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []domain.DeviceSeat
	for rows.Next() {
		var d domain.DeviceSeat
		if err := rows.Scan(&d.Subject, &d.ProductID, &d.DeviceID, &d.DeviceName, &d.Platform, &d.LastSeenAt, &d.CreatedAt); err != nil {
			return nil, err
		}
		list = append(list, d)
	}
	return list, rows.Err()
}

func (s *PostgresStore) DeleteDeviceSeat(ctx context.Context, subject, productID, deviceID string) error {
	_, err := s.db.ExecContext(ctx, `
DELETE FROM device_seats WHERE subject = $1 AND product_id = $2 AND device_id = $3;`,
		subject, productID, deviceID)
	return err
}

func (s *PostgresStore) ExpireSubscriptions(ctx context.Context, now time.Time, limit int) ([]domain.Subscription, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.QueryContext(ctx, `
UPDATE subscriptions
SET status = 'expired', updated_at = $1
WHERE id IN (
  SELECT id FROM subscriptions
  WHERE status = 'active' AND expires_at <= $1
  ORDER BY expires_at ASC
  FOR UPDATE SKIP LOCKED
  LIMIT $2
)
RETURNING id, subject, product_id, tier, status, max_devices, started_at, expires_at, COALESCE(last_order_id, ''), updated_at;`,
		now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Subscription
	for rows.Next() {
		var sub domain.Subscription
		var tier, status string
		if err := rows.Scan(&sub.ID, &sub.Subject, &sub.ProductID, &tier, &status, &sub.MaxDevices, &sub.StartedAt, &sub.ExpiresAt, &sub.LastOrderID, &sub.UpdatedAt); err != nil {
			return nil, err
		}
		sub.Tier = domain.Tier(tier)
		sub.Status = domain.SubscriptionStatus(status)
		out = append(out, sub)
	}
	return out, rows.Err()
}

func (s *PostgresStore) CloseExpiredPendingOrders(ctx context.Context, now time.Time, limit int) (int, error) {
	if limit <= 0 {
		limit = 200
	}
	res, err := s.db.ExecContext(ctx, `
UPDATE orders
SET status = 'closed', updated_at = $1
WHERE id IN (
  SELECT id FROM orders
  WHERE status = 'pending' AND expires_at <= $1
  ORDER BY expires_at ASC
  FOR UPDATE SKIP LOCKED
  LIMIT $2
);`, now, limit)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func (s *PostgresStore) PruneStaleDeviceSeats(ctx context.Context, cutoff time.Time, limit int) (int, error) {
	if limit <= 0 {
		limit = 200
	}
	res, err := s.db.ExecContext(ctx, `
DELETE FROM device_seats
WHERE (subject, product_id, device_id) IN (
  SELECT subject, product_id, device_id FROM device_seats
  WHERE last_seen_at <= $1
  ORDER BY last_seen_at ASC
  FOR UPDATE SKIP LOCKED
  LIMIT $2
);`, cutoff, limit)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func nullString(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}
