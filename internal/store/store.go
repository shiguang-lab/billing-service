package store

import (
	"context"
	"errors"
	"time"

	"github.com/shiguanglab/billing-service/internal/domain"
)

var (
	ErrNotFound         = errors.New("not found")
	ErrAlreadyProcessed = errors.New("webhook already processed")
)

// Store defines persistence operations for plans, orders, subscriptions, device seats, and cleanup.
type Store interface {
	ListPlans(ctx context.Context, productID string) ([]domain.Plan, error)
	GetPlan(ctx context.Context, planID string) (domain.Plan, error)

	CreateOrder(ctx context.Context, order domain.Order) error
	GetOrder(ctx context.Context, orderID string) (domain.Order, error)
	MarkOrderPaidAndActivateSubscription(
		ctx context.Context,
		provider, eventID, orderID, providerTxnID string,
		now time.Time,
		plan domain.Plan,
	) (domain.Order, domain.Subscription, error)

	GetSubscription(ctx context.Context, subject, productID string) (domain.Subscription, error)

	UpsertDeviceSeat(ctx context.Context, seat domain.DeviceSeat, maxDevices int) ([]domain.DeviceSeat, error)
	ListDeviceSeats(ctx context.Context, subject, productID string) ([]domain.DeviceSeat, error)
	DeleteDeviceSeat(ctx context.Context, subject, productID, deviceID string) error

	// Scheduled cleanup operations
	ExpireSubscriptions(ctx context.Context, now time.Time, limit int) ([]domain.Subscription, error)
	CloseExpiredPendingOrders(ctx context.Context, now time.Time, limit int) (int, error)
	PruneStaleDeviceSeats(ctx context.Context, cutoff time.Time, limit int) (int, error)
}
