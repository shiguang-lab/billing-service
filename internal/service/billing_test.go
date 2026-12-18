package service_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	"github.com/shiguanglab/billing-service/internal/domain"
	"github.com/shiguanglab/billing-service/internal/service"
	"github.com/shiguanglab/billing-service/internal/store"
	"github.com/shiguanglab/billing-service/internal/token"
	"github.com/shiguanglab/billing-service/internal/worker"
)

func TestOrderWebhookLicenseAndCleanupFlow(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	signer, err := token.NewSigner("k1", "")
	if err != nil {
		t.Fatal(err)
	}
	secret := "whsec_test_123"
	svc := service.NewBillingService(st, signer, secret)

	// 1. Before purchase -> Free tier, max 1 device
	ent, err := svc.GetEffectiveEntitlement(ctx, "user-1", "askable")
	if err != nil || ent.Tier != domain.TierFree || ent.MaxDevices != 1 {
		t.Fatalf("expected free tier before purchase, got %+v err=%v", ent, err)
	}

	// 2. Create order & process signed webhook
	order, err := svc.CreateOrder(ctx, "user-1", "askable:pro:monthly", "wechat")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GetOrder(ctx, "other-user", order.ID); err != store.ErrNotFound {
		t.Fatalf("expected ErrNotFound for another user's order, got %v", err)
	}
	if gotOrder, err := svc.GetOrder(ctx, "user-1", order.ID); err != nil || gotOrder.ID != order.ID {
		t.Fatalf("expected GetOrder to succeed for owner, got %+v err=%v", gotOrder, err)
	}
	raw := []byte(`{"eventId":"evt-1","orderId":"` + order.ID + `","providerTxnId":"wx-1"}`)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(raw)
	sig := hex.EncodeToString(mac.Sum(nil))

	_, sub, err := svc.ProcessWebhook(ctx, "wechat", "evt-1", order.ID, "wx-1", sig, raw)
	if err != nil || sub.Tier != domain.TierPro || sub.MaxDevices != 6 {
		t.Fatalf("expected active pro subscription, got %+v err=%v", sub, err)
	}

	// 3. Idempotent webhook replay must not double-extend
	_, sub2, err := svc.ProcessWebhook(ctx, "wechat", "evt-1", order.ID, "wx-1", sig, raw)
	if err != store.ErrAlreadyProcessed || !sub2.ExpiresAt.Equal(sub.ExpiresAt) {
		t.Fatalf("expected ErrAlreadyProcessed without double extension, got err=%v", err)
	}

	// 4. Issue desktop license token & bind devices
	res, err := svc.IssueDesktopLicense(ctx, "user-1", "askable", "dev-1", "MacBook Pro", "darwin")
	if err != nil || res.Entitlement.Tier != domain.TierPro || res.LicenseToken == "" || len(res.Devices) != 1 {
		t.Fatalf("unexpected desktop license result: %+v err=%v", res, err)
	}

	// 5. Scheduled cleanup closes expired pending orders & prunes stale devices
	_, err = svc.CreateOrder(ctx, "user-2", "askable:pro:monthly", "alipay")
	if err != nil {
		t.Fatal(err)
	}
	w := worker.NewCleanupWorker(st, worker.CleanupConfig{
		DeviceStaleDays: 30,
		BatchSize:       100,
	})
	w.RunOnce(ctx)

	// Force-expire user-1's subscription by sweeping 40 days into the future
	expired, err := st.ExpireSubscriptions(ctx, time.Now().UTC().Add(40*24*time.Hour), 100)
	if err != nil || len(expired) != 1 || expired[0].Subject != "user-1" {
		t.Fatalf("expected 1 expired subscription for user-1, got %+v err=%v", expired, err)
	}
	entAfter, _ := svc.GetEffectiveEntitlement(ctx, "user-1", "askable")
	if entAfter.Tier != domain.TierFree {
		t.Fatalf("expected downgrade to free after expiry, got %+v", entAfter)
	}
}
