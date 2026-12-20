package domain

import "time"

// Tier represents a subscription level.
type Tier string

const (
	TierFree  Tier = "free"
	TierPro   Tier = "pro"
	TierUltra Tier = "ultra"
)

// OrderStatus represents the lifecycle state of a payment order.
type OrderStatus string

const (
	OrderPending  OrderStatus = "pending"
	OrderPaid     OrderStatus = "paid"
	OrderClosed   OrderStatus = "closed"
	OrderRefunded OrderStatus = "refunded"
)

// SubscriptionStatus represents the lifecycle state of a user subscription.
type SubscriptionStatus string

const (
	SubActive   SubscriptionStatus = "active"
	SubExpired  SubscriptionStatus = "expired"
	SubCanceled SubscriptionStatus = "canceled"
)

// Plan defines a purchasable subscription SKU.
type Plan struct {
	ID           string `json:"id"`
	ProductID    string `json:"productId"`
	Tier         Tier   `json:"tier"`
	Name         string `json:"name"`
	BillingCycle string `json:"billingCycle"` // monthly | yearly | lifetime
	PriceCents   int64  `json:"priceCents"`
	Currency     string `json:"currency"`
	DurationDays int    `json:"durationDays"`
	MaxDevices   int    `json:"maxDevices"`
	Active       bool   `json:"active"`
}

// Order represents a payment order created by a user.
type Order struct {
	ID            string      `json:"id"`
	Subject       string      `json:"subject"`
	ProductID     string      `json:"productId"`
	PlanID        string      `json:"planId"`
	AmountCents   int64       `json:"amountCents"`
	Currency      string      `json:"currency"`
	Provider      string      `json:"provider"`
	ProviderTxnID string      `json:"providerTxnId,omitempty"`
	Status        OrderStatus `json:"status"`
	ExpiresAt     time.Time   `json:"expiresAt"`
	PaidAt        *time.Time  `json:"paidAt,omitempty"`
	CreatedAt     time.Time   `json:"createdAt"`
	UpdatedAt     time.Time   `json:"updatedAt"`
}

// Subscription represents a user's active or expired subscription for a product.
type Subscription struct {
	ID          string             `json:"id"`
	Subject     string             `json:"subject"`
	ProductID   string             `json:"productId"`
	Tier        Tier               `json:"tier"`
	Status      SubscriptionStatus `json:"status"`
	MaxDevices  int                `json:"maxDevices"`
	StartedAt   time.Time          `json:"startedAt"`
	ExpiresAt   time.Time          `json:"expiresAt"`
	LastOrderID string             `json:"lastOrderId,omitempty"`
	UpdatedAt   time.Time          `json:"updatedAt"`
}

// IsCurrentlyActive reports whether the subscription is active at time now.
func (s Subscription) IsCurrentlyActive(now time.Time) bool {
	return s.Status == SubActive && s.ExpiresAt.After(now)
}

// Trial length and the Pro device cap applied while a trial is active.
const (
	TrialDurationDays    = 30
	TrialMaxDevices      = 1
	TrialStatusActive    = "active"
	TrialStatusExpired   = "expired"
	TrialStatusConverted = "converted"
)

// TrialGrant is a one-time Pro trial bound to one account and one hardware device.
type TrialGrant struct {
	ID         string     `json:"id"`
	ProductID  string     `json:"productId"`
	Subject    string     `json:"subject"`
	DeviceID   string     `json:"deviceId"`
	DeviceName string     `json:"deviceName,omitempty"`
	Platform   string     `json:"platform,omitempty"`
	Status     string     `json:"status"`
	StartedAt  time.Time  `json:"startedAt"`
	ExpiresAt  time.Time  `json:"expiresAt"`
	EndedAt    *time.Time `json:"endedAt,omitempty"`
	UpdatedAt  time.Time  `json:"updatedAt"`
}

// IsActive reports whether the trial still grants Pro at time now.
func (t TrialGrant) IsActive(now time.Time) bool {
	return t.Status == TrialStatusActive && t.ExpiresAt.After(now)
}

// DeviceSeat tracks a bound client device for a user's product subscription.
type DeviceSeat struct {
	Subject    string    `json:"subject"`
	ProductID  string    `json:"productId"`
	DeviceID   string    `json:"deviceId"`
	DeviceName string    `json:"deviceName,omitempty"`
	Platform   string    `json:"platform,omitempty"`
	LastSeenAt time.Time `json:"lastSeenAt"`
	CreatedAt  time.Time `json:"createdAt"`
}

// DefaultPlans returns the built-in Askable subscription catalog.
func DefaultPlans() []Plan {
	return []Plan{
		{
			ID:           "askable:pro:monthly",
			ProductID:    "askable",
			Tier:         TierPro,
			Name:         "Askable Pro 专业版（月付）",
			BillingCycle: "monthly",
			PriceCents:   1490,
			Currency:     "CNY",
			DurationDays: 31,
			MaxDevices:   6,
			Active:       true,
		},
		{
			ID:           "askable:pro:yearly",
			ProductID:    "askable",
			Tier:         TierPro,
			Name:         "Askable Pro 专业版（年付）",
			BillingCycle: "yearly",
			PriceCents:   9900,
			Currency:     "CNY",
			DurationDays: 366,
			MaxDevices:   6,
			Active:       true,
		},
		{
			ID:           "askable:pro:lifetime",
			ProductID:    "askable",
			Tier:         TierPro,
			Name:         "Askable Pro 专业版（终身）",
			BillingCycle: "lifetime",
			PriceCents:   29900,
			Currency:     "CNY",
			DurationDays: 36500,
			MaxDevices:   6,
			Active:       true,
		},
		{
			ID:           "askable:ultra:monthly",
			ProductID:    "askable",
			Tier:         TierUltra,
			Name:         "Askable Ultra 旗舰版（月付）",
			BillingCycle: "monthly",
			PriceCents:   2900,
			Currency:     "CNY",
			DurationDays: 31,
			MaxDevices:   10,
			Active:       true,
		},
		{
			ID:           "askable:ultra:yearly",
			ProductID:    "askable",
			Tier:         TierUltra,
			Name:         "Askable Ultra 旗舰版（年付）",
			BillingCycle: "yearly",
			PriceCents:   19900,
			Currency:     "CNY",
			DurationDays: 366,
			MaxDevices:   10,
			Active:       true,
		},
		{
			ID:           "askable:ultra:lifetime",
			ProductID:    "askable",
			Tier:         TierUltra,
			Name:         "Askable Ultra 旗舰版（终身）",
			BillingCycle: "lifetime",
			PriceCents:   49900,
			Currency:     "CNY",
			DurationDays: 36500,
			MaxDevices:   10,
			Active:       true,
		},
	}
}
