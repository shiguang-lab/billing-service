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
	ErrTrialIneligible         = errors.New("trial ineligible")
)

// EffectiveEntitlement summarizes a user's real-time subscription state.
type EffectiveEntitlement struct {
	Subject    string      `json:"subject"`
	ProductID  string      `json:"productId"`
	Tier       domain.Tier `json:"tier"`
	Source     string      `json:"source"`
	MaxDevices int         `json:"maxDevices"`
	ExpiresAt  *time.Time  `json:"expiresAt,omitempty"`
}

// TrialStatus is the desktop view of trial eligibility and the active grant.
type TrialStatus struct {
	Eligible      bool       `json:"eligible"`
	Active        bool       `json:"active"`
	Reason        string     `json:"reason,omitempty"`
	ReasonText    string     `json:"reasonText,omitempty"`
	Plan          string     `json:"plan,omitempty"`
	Source        string     `json:"source,omitempty"`
	DeviceID      string     `json:"deviceId,omitempty"`
	StartedAt     *time.Time `json:"startedAt,omitempty"`
	ExpiresAt     *time.Time `json:"expiresAt,omitempty"`
	RemainingDays int        `json:"remainingDays"`
}

// TrialError carries a stable reason for an ineligible trial start.
type TrialError struct {
	Status TrialStatus
}

func (e *TrialError) Error() string {
	if e.Status.ReasonText != "" {
		return e.Status.ReasonText
	}
	return ErrTrialIneligible.Error()
}

func (e *TrialError) Unwrap() error { return ErrTrialIneligible }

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

// SetNow overrides the service clock. Tests use it to expire a trial.
func (s *BillingService) SetNow(now func() time.Time) {
	if now != nil {
		s.now = now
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
	paidOrder, sub, err := s.store.MarkOrderPaidAndActivateSubscription(ctx, provider, eventID, orderID, providerTxnID, s.now().UTC(), plan)
	if err != nil {
		return paidOrder, sub, err
	}
	now := s.now().UTC()
	_ = s.store.EndTrial(ctx, order.ProductID, order.Subject, domain.TrialStatusConverted, now)
	if seats, seatErr := s.store.ListDeviceSeats(ctx, order.Subject, order.ProductID); seatErr == nil {
		for _, seat := range seats {
			_ = s.store.RecordPaidDevice(ctx, order.ProductID, seat.DeviceID, order.Subject, now)
		}
	}
	return paidOrder, sub, nil
}

// GetEffectiveEntitlement evaluates the user's real-time tier without waiting for the cleanup cron.
// An active trial is reported as Pro so cloud sync receives the Pro quota.
func (s *BillingService) GetEffectiveEntitlement(ctx context.Context, subject, productID string) (EffectiveEntitlement, error) {
	ent, _, err := s.accountEntitlement(ctx, subject, productID)
	return ent, err
}

func (s *BillingService) accountEntitlement(ctx context.Context, subject, productID string) (EffectiveEntitlement, *domain.TrialGrant, error) {
	now := s.now().UTC()
	sub, err := s.store.GetSubscription(ctx, subject, productID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return EffectiveEntitlement{}, nil, err
	}
	if err == nil && sub.IsCurrentlyActive(now) {
		exp := sub.ExpiresAt
		return EffectiveEntitlement{
			Subject:    subject,
			ProductID:  productID,
			Tier:       sub.Tier,
			Source:     "paid",
			MaxDevices: sub.MaxDevices,
			ExpiresAt:  &exp,
		}, nil, nil
	}
	trial, err := s.store.GetTrialBySubject(ctx, productID, subject)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return EffectiveEntitlement{}, nil, err
	}
	if err == nil && trial.IsActive(now) {
		exp := trial.ExpiresAt
		return EffectiveEntitlement{
			Subject:    subject,
			ProductID:  productID,
			Tier:       domain.TierPro,
			Source:     "trial",
			MaxDevices: domain.TrialMaxDevices,
			ExpiresAt:  &exp,
		}, &trial, nil
	}
	return EffectiveEntitlement{
		Subject:    subject,
		ProductID:  productID,
		Tier:       domain.TierFree,
		Source:     "free",
		MaxDevices: 1,
	}, nil, nil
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
	ent, trial, err := s.accountEntitlement(ctx, subject, productID)
	if err != nil {
		return DesktopLicenseResult{}, err
	}
	now := s.now().UTC()
	// A trial is bound to the hardware device that claimed it. Other devices stay Free.
	if ent.Source == "trial" && (trial == nil || deviceID == "" || deviceID != trial.DeviceID) {
		ent = EffectiveEntitlement{
			Subject:    subject,
			ProductID:  productID,
			Tier:       domain.TierFree,
			Source:     "free",
			MaxDevices: 1,
		}
	}
	var seats []domain.DeviceSeat
	bindSeat := deviceID != "" && !(ent.Source == "free" && trial != nil && trial.IsActive(now) && deviceID != trial.DeviceID)
	if bindSeat {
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
	if ent.Source == "paid" && deviceID != "" {
		_ = s.store.RecordPaidDevice(ctx, productID, deviceID, subject, now)
	}

	// Cap offline license TTL at 7 days and never past subscription or trial expiration.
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
	var quotas map[string]int
	if ent.Source == "trial" {
		quotas = map[string]int{"devices.max": domain.TrialMaxDevices}
	}
	var planExp int64
	if ent.ExpiresAt != nil {
		planExp = ent.ExpiresAt.Unix()
	}
	tok, err := s.signer.IssueLicenseToken(token.LicenseClaims{
		Subject:       subject,
		DeviceID:      deviceID,
		Plan:          string(ent.Tier),
		Source:        ent.Source,
		PlanExpiresAt: planExp,
		Entitlements:  entitlements,
		Quotas:        quotas,
		IssuedAt:      now.Unix(),
		ExpiresAt:     tokenExp.Unix(),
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

// GetTrialStatus reports whether subject can start a trial on deviceID.
func (s *BillingService) GetTrialStatus(ctx context.Context, subject, productID, deviceID string) (TrialStatus, error) {
	subject = strings.TrimSpace(subject)
	productID = strings.TrimSpace(productID)
	deviceID = strings.TrimSpace(deviceID)
	if subject == "" || productID == "" {
		return TrialStatus{}, ErrInvalidInput
	}
	return s.evaluateTrial(ctx, subject, productID, deviceID)
}

// StartTrial claims a 30-day Pro trial for an eligible account and device.
// Repeating the call on the same active device returns the existing grant.
func (s *BillingService) StartTrial(ctx context.Context, subject, productID, deviceID, deviceName, platform string) (TrialStatus, error) {
	subject = strings.TrimSpace(subject)
	productID = strings.TrimSpace(productID)
	deviceID = strings.TrimSpace(deviceID)
	if subject == "" || productID == "" || deviceID == "" {
		return TrialStatus{}, ErrInvalidInput
	}
	status, err := s.evaluateTrial(ctx, subject, productID, deviceID)
	if err != nil {
		return TrialStatus{}, err
	}
	if status.Active {
		return status, nil
	}
	if !status.Eligible {
		return status, &TrialError{Status: status}
	}
	now := s.now().UTC()
	grant := domain.TrialGrant{
		ID:         newID("trl"),
		ProductID:  productID,
		Subject:    subject,
		DeviceID:   deviceID,
		DeviceName: strings.TrimSpace(deviceName),
		Platform:   strings.TrimSpace(platform),
		Status:     domain.TrialStatusActive,
		StartedAt:  now,
		ExpiresAt:  now.Add(time.Duration(domain.TrialDurationDays) * 24 * time.Hour),
		UpdatedAt:  now,
	}
	if err := s.store.CreateTrial(ctx, grant); err != nil {
		if errors.Is(err, store.ErrConflict) {
			status, evalErr := s.evaluateTrial(ctx, subject, productID, deviceID)
			if evalErr != nil {
				return TrialStatus{}, evalErr
			}
			if status.Active {
				return status, nil
			}
			return status, &TrialError{Status: status}
		}
		return TrialStatus{}, err
	}
	if _, err := s.store.UpsertDeviceSeat(ctx, domain.DeviceSeat{
		Subject:    subject,
		ProductID:  productID,
		DeviceID:   deviceID,
		DeviceName: grant.DeviceName,
		Platform:   grant.Platform,
		LastSeenAt: now,
		CreatedAt:  now,
	}, domain.TrialMaxDevices); err != nil {
		return TrialStatus{}, err
	}
	return s.evaluateTrial(ctx, subject, productID, deviceID)
}

func (s *BillingService) evaluateTrial(ctx context.Context, subject, productID, deviceID string) (TrialStatus, error) {
	now := s.now().UTC()
	if deviceID == "" {
		return TrialStatus{Reason: "device_required", ReasonText: "无法识别当前设备"}, nil
	}

	sub, err := s.store.GetSubscription(ctx, subject, productID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return TrialStatus{}, err
	}
	paidHistory := err == nil
	if paidHistory && sub.IsCurrentlyActive(now) {
		return TrialStatus{Reason: "paid_active", ReasonText: "当前已是付费会员"}, nil
	}

	accountTrial, err := s.store.GetTrialBySubject(ctx, productID, subject)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return TrialStatus{}, err
	}
	if err == nil {
		if accountTrial.IsActive(now) && accountTrial.DeviceID == deviceID {
			return activeTrialStatus(accountTrial, now), nil
		}
		if accountTrial.IsActive(now) {
			return TrialStatus{Reason: "trial_other_device", ReasonText: "试用已绑定本账号的另一台设备"}, nil
		}
		return TrialStatus{Reason: "account_trial_used", ReasonText: "这个账号已使用过试用"}, nil
	}

	_, err = s.store.GetTrialByDevice(ctx, productID, deviceID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return TrialStatus{}, err
	}
	if err == nil {
		return TrialStatus{Reason: "device_trial_used", ReasonText: "这台设备已使用过试用"}, nil
	}
	if paidHistory {
		return TrialStatus{Reason: "account_paid", ReasonText: "这个账号已开通过付费会员"}, nil
	}
	usedPaid, err := s.store.DeviceUsedPaid(ctx, productID, deviceID)
	if err != nil {
		return TrialStatus{}, err
	}
	if usedPaid {
		return TrialStatus{Reason: "device_paid_used", ReasonText: "这台设备已使用过付费会员"}, nil
	}
	return TrialStatus{Eligible: true, Plan: string(domain.TierPro), Source: "trial"}, nil
}

func activeTrialStatus(trial domain.TrialGrant, now time.Time) TrialStatus {
	started := trial.StartedAt
	expires := trial.ExpiresAt
	return TrialStatus{
		Active:        true,
		Plan:          string(domain.TierPro),
		Source:        "trial",
		DeviceID:      trial.DeviceID,
		StartedAt:     &started,
		ExpiresAt:     &expires,
		RemainingDays: remainingTrialDays(now, trial.ExpiresAt),
	}
}

func remainingTrialDays(now, exp time.Time) int {
	if !exp.After(now) {
		return 0
	}
	d := exp.Sub(now)
	days := int(d / (24 * time.Hour))
	if d%(24*time.Hour) != 0 {
		days++
	}
	if days < 1 {
		return 1
	}
	return days
}

func newID(prefix string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return prefix + "_" + hex.EncodeToString(b)
}
