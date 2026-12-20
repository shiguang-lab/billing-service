package service_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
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

func signWebhook(secret, raw string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(raw))
	return hex.EncodeToString(mac.Sum(nil))
}

func TestTrialIsProOncePerAccountAndDevice(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	signer, err := token.NewSigner("k1", "")
	if err != nil {
		t.Fatal(err)
	}
	secret := "whsec_trial"
	svc := service.NewBillingService(st, signer, secret)
	now := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	svc.SetNow(func() time.Time { return now })

	status, err := svc.GetTrialStatus(ctx, "user-a", "askable", "dev-a")
	if err != nil || !status.Eligible {
		t.Fatalf("expected eligible trial, got %+v err=%v", status, err)
	}
	started, err := svc.StartTrial(ctx, "user-a", "askable", "dev-a", "Mac", "darwin")
	if err != nil || !started.Active || started.RemainingDays != 30 || started.Plan != "pro" {
		t.Fatalf("expected 30-day pro trial, got %+v err=%v", started, err)
	}
	again, err := svc.StartTrial(ctx, "user-a", "askable", "dev-a", "Mac", "darwin")
	if err != nil || !again.Active || again.ExpiresAt == nil || !again.ExpiresAt.Equal(*started.ExpiresAt) {
		t.Fatalf("same device should continue the existing trial, got %+v err=%v", again, err)
	}

	ent, err := svc.GetEffectiveEntitlement(ctx, "user-a", "askable")
	if err != nil || ent.Tier != domain.TierPro || ent.Source != "trial" || ent.MaxDevices != 1 {
		t.Fatalf("trial entitlement should be pro with 1 device, got %+v err=%v", ent, err)
	}

	lic, err := svc.IssueDesktopLicense(ctx, "user-a", "askable", "dev-a", "Mac", "darwin")
	if err != nil || lic.Entitlement.Source != "trial" || lic.Entitlement.Tier != domain.TierPro {
		t.Fatalf("trial device license: %+v err=%v", lic, err)
	}
	other, err := svc.IssueDesktopLicense(ctx, "user-a", "askable", "dev-b", "Other", "darwin")
	if err != nil || other.Entitlement.Tier != domain.TierFree {
		t.Fatalf("other device must stay free during trial, got %+v err=%v", other, err)
	}

	if _, err := svc.StartTrial(ctx, "user-b", "askable", "dev-a", "Mac", "darwin"); err == nil {
		t.Fatal("a used device must not start another account trial")
	} else if !strings.Contains(err.Error(), "这台设备已使用过试用") {
		t.Fatalf("expected device trial reason, got %v", err)
	}
	if _, err := svc.StartTrial(ctx, "user-a", "askable", "dev-c", "Mac", "darwin"); err == nil {
		t.Fatal("trial account must not move to another device")
	}

	order, err := svc.CreateOrder(ctx, "user-a", "askable:pro:monthly", "wechat")
	if err != nil {
		t.Fatal(err)
	}
	raw := `{"eventId":"evt-trial","orderId":"` + order.ID + `","providerTxnId":"wx-trial"}`
	_, sub, err := svc.ProcessWebhook(ctx, "wechat", "evt-trial", order.ID, "wx-trial", signWebhook(secret, raw), []byte(raw))
	if err != nil || sub.MaxDevices != 6 {
		t.Fatalf("purchase should activate paid pro, got %+v err=%v", sub, err)
	}
	wantExp := now.Add(31 * 24 * time.Hour)
	if sub.ExpiresAt.Sub(wantExp) > time.Minute || wantExp.Sub(sub.ExpiresAt) > time.Minute {
		t.Fatalf("paid duration must not stack remaining trial days, got %s want %s", sub.ExpiresAt, wantExp)
	}
	paid, err := svc.GetEffectiveEntitlement(ctx, "user-a", "askable")
	if err != nil || paid.Source != "paid" || paid.Tier != domain.TierPro || paid.MaxDevices != 6 {
		t.Fatalf("purchase should replace trial, got %+v err=%v", paid, err)
	}

	svc.SetNow(func() time.Time { return now.Add(40 * 24 * time.Hour) })
	if _, err := st.ExpireSubscriptions(ctx, now.Add(40*24*time.Hour), 10); err != nil {
		t.Fatal(err)
	}
	blocked, err := svc.GetTrialStatus(ctx, "user-a", "askable", "dev-new")
	if err != nil || blocked.Eligible || blocked.Reason != "account_trial_used" {
		t.Fatalf("account that trialed must not trial again, got %+v err=%v", blocked, err)
	}
}

func TestTrialRejectsPaidDeviceAndExpires(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	signer, err := token.NewSigner("k1", "")
	if err != nil {
		t.Fatal(err)
	}
	secret := "whsec_paid"
	svc := service.NewBillingService(st, signer, secret)
	now := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	svc.SetNow(func() time.Time { return now })

	order, err := svc.CreateOrder(ctx, "buyer", "askable:ultra:monthly", "wechat")
	if err != nil {
		t.Fatal(err)
	}
	raw := `{"eventId":"evt-paid","orderId":"` + order.ID + `","providerTxnId":"wx-paid"}`
	if _, _, err := svc.ProcessWebhook(ctx, "wechat", "evt-paid", order.ID, "wx-paid", signWebhook(secret, raw), []byte(raw)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.IssueDesktopLicense(ctx, "buyer", "askable", "dev-paid", "Mac", "darwin"); err != nil {
		t.Fatal(err)
	}
	status, err := svc.GetTrialStatus(ctx, "fresh", "askable", "dev-paid")
	if err != nil || status.Eligible || status.ReasonText != "这台设备已使用过付费会员" {
		t.Fatalf("paid device must block a new trial, got %+v err=%v", status, err)
	}

	started, err := svc.StartTrial(ctx, "trial-user", "askable", "dev-trial", "Mac", "darwin")
	if err != nil || !started.Active {
		t.Fatalf("start trial: %+v err=%v", started, err)
	}
	svc.SetNow(func() time.Time { return now.Add(31 * 24 * time.Hour) })
	ent, err := svc.GetEffectiveEntitlement(ctx, "trial-user", "askable")
	if err != nil || ent.Tier != domain.TierFree || ent.Source != "free" {
		t.Fatalf("expired trial should return free, got %+v err=%v", ent, err)
	}
	expired, err := svc.GetTrialStatus(ctx, "trial-user", "askable", "dev-trial")
	if err != nil || expired.Eligible || expired.Active {
		t.Fatalf("expired trial must stay ineligible, got %+v err=%v", expired, err)
	}
}

func TestCatalogIncludesLifetimeAndLowerPrices(t *testing.T) {
	plans := domain.DefaultPlans()
	if len(plans) != 6 {
		t.Fatalf("expected 6 purchasable plans, got %d", len(plans))
	}
	byID := map[string]domain.Plan{}
	for _, p := range plans {
		byID[p.ID] = p
	}
	want := map[string]int64{
		"askable:pro:monthly":    1490,
		"askable:pro:yearly":     9900,
		"askable:pro:lifetime":   29900,
		"askable:ultra:monthly":  2900,
		"askable:ultra:yearly":   19900,
		"askable:ultra:lifetime": 49900,
	}
	for id, price := range want {
		p, ok := byID[id]
		if !ok {
			t.Fatalf("missing plan %s", id)
		}
		if p.PriceCents != price {
			t.Fatalf("%s price = %d, want %d", id, p.PriceCents, price)
		}
	}
	life := byID["askable:pro:lifetime"]
	if life.BillingCycle != "lifetime" || life.DurationDays < 3650 {
		t.Fatalf("lifetime plan not configured as permanent: %+v", life)
	}

	st := store.NewMemoryStore()
	listed, err := st.ListPlans(context.Background(), "askable")
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 6 {
		t.Fatalf("memory store should expose lifetime plans, got %d", len(listed))
	}
}
