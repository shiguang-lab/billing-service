package service

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/shiguanglab/billing-service/internal/domain"
	"github.com/shiguanglab/billing-service/internal/store"
	"github.com/shiguanglab/billing-service/internal/token"
)

var (
	ErrInvalidWebhookSignature = errors.New("invalid webhook signature")
	ErrInvalidInput            = errors.New("invalid input")
)

// EffectiveEntitlement summarizes a user's real-time subscription state.
type EffectiveEntitlement struct {
	Subject    string     `json:"subject"`
	ProductID  string     `json:"productId"`
	Tier       domain.Tier `json:"tier"`
	MaxDevices int        `json:"maxDevices"`
	ExpiresAt  *time.Time `json:"expiresAt,omitempty"`
}

// DesktopLicenseResult is returned to Askable desktop clients.
type DesktopLicenseResult struct {
	Entitlement  EffectiveEntitlement `json:"entitlement"`
	LicenseToken string               `json:"licenseToken"`
	Devices      []domain.DeviceSeat  `json:"devices"`
}

// BillingService implements order creation, webhook processing, real-time entitlement checks, and device binding.
type BillingService struct {
	store         store.Store
	signer        *token.Signer
	webhookSecret string
	now           func() time.Time
}

// NewBillingService constructs a BillingService.
func NewBillingService(st store.Store, signer *token.Signer, webhookSecret string) *BillingService {
	return &BillingService{
		store:         st,
		signer:        signer,
		webhookSecret: webhookSecret,
		now:           time.Now,
	}
}

// ListPlans returns active purchasable plans for a product.
func (s *BillingService) ListPlans(ctx context.Context, productID string) ([]domain.Plan, error) {
	return s.store.ListPlans(ctx, productID)
}

// CreateOrder creates a 30-minute pending payment order.
func (s *BillingService) CreateOrder(ctx context.Context, subject, planID, provider string) (domain.Order, error) {
	subject = strings.TrimSpace(subject)
	planID = strings.TrimSpace(planID)
	provider = strings.ToLower(strings.TrimSpace(provider))
	if subject == "" || planID == "" {
		return domain.Order{}, ErrInvalidInput
	}
	if provider == "" {
		provider = "wechat"
	}
	plan, err := s.store.GetPlan(ctx, planID)
	if err != nil {
		return domain.Order{}, err
	}
	now := s.now().UTC()
	order := domain.Order{
		ID:          newID("ord"),
		Subject:     subject,
		ProductID:   plan.ProductID,
		PlanID:      plan.ID,
		AmountCents: plan.PriceCents,
		Currency:    plan.Currency,
		Provider:    provider,
		Status:      domain.OrderPending,
		ExpiresAt:   now.Add(30 * time.Minute),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := s.store.CreateOrder(ctx, order); err != nil {
		return domain.Order{}, err
	}
	return order, nil
}

// GetOrder returns an order owned by subject.
func (s *BillingService) GetOrder(ctx context.Context, subject, orderID string) (domain.Order, error) {
	order, err := s.store.GetOrder(ctx, strings.TrimSpace(orderID))
	if err != nil {
		return domain.Order{}, err
	}
	if order.Subject != subject {
		return domain.Order{}, store.ErrNotFound
	}
	return order, nil
}

// ProcessWebhook verifies the provider HMAC signature and idempotently activates/extends the subscription.
func (s *BillingService) ProcessWebhook(
	ctx context.Context,
	provider, eventID, orderID, providerTxnID, signature string,
	rawBody []byte,
) (domain.Order, domain.Subscription, error) {
	if s.webhookSecret != "" {
		mac := hmac.New(sha256.New, []byte(s.webhookSecret))
		mac.Write(rawBody)
		expected := hex.EncodeToString(mac.Sum(nil))
		if !hmac.Equal([]byte(strings.ToLower(strings.TrimSpace(signature))), []byte(expected)) {
			return domain.Order{}, domain.Subscription{}, ErrInvalidWebhookSignature
		}
	}
	order, err := s.store.GetOrder(ctx, orderID)
	if err != nil {
		return domain.Order{}, domain.Subscription{}, err
	}
	plan, err := s.store.GetPlan(ctx, order.PlanID)
	if err != nil {
		return domain.Order{}, domain.Subscription{}, err
	}
	return s.store.MarkOrderPaidAndActivateSubscription(ctx, provider, eventID, orderID, providerTxnID, s.now().UTC(), plan)
}

// GetEffectiveEntitlement evaluates the user's real-time tier without waiting for the cleanup cron.
func (s *BillingService) GetEffectiveEntitlement(ctx context.Context, subject, productID string) (EffectiveEntitlement, error) {
	now := s.now().UTC()
	sub, err := s.store.GetSubscription(ctx, subject, productID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return EffectiveEntitlement{
				Subject:    subject,
				ProductID:  productID,
				Tier:       domain.TierFree,
				MaxDevices: 1,
			}, nil
		}
		return EffectiveEntitlement{}, err
	}
	if !sub.IsCurrentlyActive(now) {
		return EffectiveEntitlement{
			Subject:    subject,
			ProductID:  productID,
			Tier:       domain.TierFree,
			MaxDevices: 1,
		}, nil
	}
	exp := sub.ExpiresAt
	return EffectiveEntitlement{
		Subject:    subject,
		ProductID:  productID,
		Tier:       sub.Tier,
		MaxDevices: sub.MaxDevices,
		ExpiresAt:  &exp,
	}, nil
}

// IssueDesktopLicense binds the client's device seat and issues a short-lived signed license_token
// whose exp never exceeds the subscription's real expires_at.
func (s *BillingService) IssueDesktopLicense(
	ctx context.Context,
	subject, productID, deviceID, deviceName, platform string,
) (DesktopLicenseResult, error) {
	subject = strings.TrimSpace(subject)
	productID = strings.TrimSpace(productID)
	deviceID = strings.TrimSpace(deviceID)
	if subject == "" || productID == "" {
		return DesktopLicenseResult{}, ErrInvalidInput
	}
	ent, err := s.GetEffectiveEntitlement(ctx, subject, productID)
	if err != nil {
		return DesktopLicenseResult{}, err
	}
	now := s.now().UTC()
	var seats []domain.DeviceSeat
	if deviceID != "" {
		seats, err = s.store.UpsertDeviceSeat(ctx, domain.DeviceSeat{
			Subject:    subject,
			ProductID:  productID,
			DeviceID:   deviceID,
			DeviceName: deviceName,
			Platform:   platform,
			LastSeenAt: now,
			CreatedAt:  now,
		}, ent.MaxDevices)
		if err != nil {
			return DesktopLicenseResult{}, err
		}
	} else {
		seats, _ = s.store.ListDeviceSeats(ctx, subject, productID)
	}

	// Cap offline license TTL at 7 days and never past subscription expiration.
	tokenExp := now.Add(7 * 24 * time.Hour)
	if ent.Tier == domain.TierFree {
		tokenExp = now.Add(24 * time.Hour)
	}
	if ent.ExpiresAt != nil && ent.ExpiresAt.Before(tokenExp) {
		tokenExp = *ent.ExpiresAt
	}

	var entitlements []string
	if ent.Tier != domain.TierFree {
		entitlements = []string{fmt.Sprintf("%s:%s", productID, ent.Tier)}
	}
	tok, err := s.signer.IssueLicenseToken(token.LicenseClaims{
		Subject:      subject,
		DeviceID:     deviceID,
		Plan:         string(ent.Tier),
		Entitlements: entitlements,
		IssuedAt:     now.Unix(),
		ExpiresAt:    tokenExp.Unix(),
	}, now)
	if err != nil {
		return DesktopLicenseResult{}, err
	}
	return DesktopLicenseResult{
		Entitlement:  ent,
		LicenseToken: tok,
		Devices:      seats,
	}, nil
}

// ListDevices returns currently bound device seats for a user/product.
func (s *BillingService) ListDevices(ctx context.Context, subject, productID string) ([]domain.DeviceSeat, error) {
	return s.store.ListDeviceSeats(ctx, subject, productID)
}

// RemoveDevice revokes a specific device seat.
func (s *BillingService) RemoveDevice(ctx context.Context, subject, productID, deviceID string) error {
	return s.store.DeleteDeviceSeat(ctx, subject, productID, deviceID)
}

func newID(prefix string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return prefix + "_" + hex.EncodeToString(b)
}
