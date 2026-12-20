package store

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/shiguanglab/billing-service/internal/domain"
)

// MemoryStore is a thread-safe in-memory Store for local development and automated tests.
type MemoryStore struct {
	mu       sync.Mutex
	plans    map[string]domain.Plan
	orders   map[string]domain.Order
	subs     map[string]domain.Subscription // key: subject + "|" + productID
	devices  map[string]domain.DeviceSeat   // key: subject + "|" + productID + "|" + deviceID
	webhooks map[string]time.Time           // key: provider + "|" + eventID
	trials   map[string]domain.TrialGrant   // key: productID + "|" + subject
	trialDev map[string]string              // key: productID + "|" + deviceID -> subject
	paidDev  map[string]string              // key: productID + "|" + deviceID -> subject
}

// NewMemoryStore initializes a MemoryStore seeded with DefaultPlans.
func NewMemoryStore() *MemoryStore {
	plans := make(map[string]domain.Plan)
	for _, p := range domain.DefaultPlans() {
		plans[p.ID] = p
	}
	return &MemoryStore{
		plans:    plans,
		orders:   make(map[string]domain.Order),
		subs:     make(map[string]domain.Subscription),
		devices:  make(map[string]domain.DeviceSeat),
		webhooks: make(map[string]time.Time),
		trials:   make(map[string]domain.TrialGrant),
		trialDev: make(map[string]string),
		paidDev:  make(map[string]string),
	}
}

func subKey(subject, productID string) string { return subject + "|" + productID }
func devKey(subject, productID, deviceID string) string {
	return subject + "|" + productID + "|" + deviceID
}

func (m *MemoryStore) ListPlans(_ context.Context, productID string) ([]domain.Plan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []domain.Plan
	for _, p := range m.plans {
		if !p.Active {
			continue
		}
		if productID == "" || p.ProductID == productID {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PriceCents < out[j].PriceCents })
	return out, nil
}

func (m *MemoryStore) GetPlan(_ context.Context, planID string) (domain.Plan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.plans[planID]
	if !ok {
		return domain.Plan{}, ErrNotFound
	}
	return p, nil
}

func (m *MemoryStore) CreateOrder(_ context.Context, order domain.Order) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.orders[order.ID] = order
	return nil
}

func (m *MemoryStore) GetOrder(_ context.Context, orderID string) (domain.Order, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.orders[orderID]
	if !ok {
		return domain.Order{}, ErrNotFound
	}
	return o, nil
}

func (m *MemoryStore) MarkOrderPaidAndActivateSubscription(
	_ context.Context,
	provider, eventID, orderID, providerTxnID string,
	now time.Time,
	plan domain.Plan,
) (domain.Order, domain.Subscription, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	wk := provider + "|" + eventID
	if _, seen := m.webhooks[wk]; seen {
		o := m.orders[orderID]
		s := m.subs[subKey(o.Subject, o.ProductID)]
		return o, s, ErrAlreadyProcessed
	}

	o, ok := m.orders[orderID]
	if !ok {
		return domain.Order{}, domain.Subscription{}, ErrNotFound
	}
	if o.Status == domain.OrderPaid {
		s := m.subs[subKey(o.Subject, o.ProductID)]
		return o, s, ErrAlreadyProcessed
	}

	o.Status = domain.OrderPaid
	o.ProviderTxnID = providerTxnID
	o.PaidAt = &now
	o.UpdatedAt = now
	m.orders[orderID] = o
	m.webhooks[wk] = now

	sk := subKey(o.Subject, plan.ProductID)
	cur, hasCur := m.subs[sk]
	start := now
	baseExp := now
	if hasCur && cur.IsCurrentlyActive(now) && cur.Tier == plan.Tier {
		// Extend existing active subscription of the same tier.
		start = cur.StartedAt
		baseExp = cur.ExpiresAt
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
	m.subs[sk] = sub
	return o, sub, nil
}

func (m *MemoryStore) GetSubscription(_ context.Context, subject, productID string) (domain.Subscription, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.subs[subKey(subject, productID)]
	if !ok {
		return domain.Subscription{}, ErrNotFound
	}
	return s, nil
}

func trialSubjectKey(productID, subject string) string { return productID + "|" + subject }
func trialDeviceKey(productID, deviceID string) string { return productID + "|" + deviceID }

func (m *MemoryStore) GetTrialBySubject(_ context.Context, productID, subject string) (domain.TrialGrant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.trials[trialSubjectKey(productID, subject)]
	if !ok {
		return domain.TrialGrant{}, ErrNotFound
	}
	return t, nil
}

func (m *MemoryStore) GetTrialByDevice(_ context.Context, productID, deviceID string) (domain.TrialGrant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	subject, ok := m.trialDev[trialDeviceKey(productID, deviceID)]
	if !ok {
		return domain.TrialGrant{}, ErrNotFound
	}
	t, ok := m.trials[trialSubjectKey(productID, subject)]
	if !ok {
		return domain.TrialGrant{}, ErrNotFound
	}
	return t, nil
}

func (m *MemoryStore) CreateTrial(_ context.Context, grant domain.TrialGrant) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	sk := trialSubjectKey(grant.ProductID, grant.Subject)
	dk := trialDeviceKey(grant.ProductID, grant.DeviceID)
	if _, ok := m.trials[sk]; ok {
		return ErrConflict
	}
	if _, ok := m.trialDev[dk]; ok {
		return ErrConflict
	}
	m.trials[sk] = grant
	m.trialDev[dk] = grant.Subject
	return nil
}

func (m *MemoryStore) EndTrial(_ context.Context, productID, subject, status string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	sk := trialSubjectKey(productID, subject)
	t, ok := m.trials[sk]
	if !ok || t.Status != domain.TrialStatusActive {
		return nil
	}
	t.Status = status
	t.EndedAt = &now
	t.UpdatedAt = now
	m.trials[sk] = t
	return nil
}

func (m *MemoryStore) ExpireTrials(_ context.Context, now time.Time, limit int) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for sk, t := range m.trials {
		if t.Status == domain.TrialStatusActive && !t.ExpiresAt.After(now) {
			t.Status = domain.TrialStatusExpired
			ended := now
			t.EndedAt = &ended
			t.UpdatedAt = now
			m.trials[sk] = t
			n++
			if limit > 0 && n >= limit {
				break
			}
		}
	}
	return n, nil
}

func (m *MemoryStore) RecordPaidDevice(_ context.Context, productID, deviceID, subject string, _ time.Time) error {
	if deviceID == "" {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	k := trialDeviceKey(productID, deviceID)
	if _, ok := m.paidDev[k]; !ok {
		m.paidDev[k] = subject
	}
	return nil
}

func (m *MemoryStore) DeviceUsedPaid(_ context.Context, productID, deviceID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.paidDev[trialDeviceKey(productID, deviceID)]
	return ok, nil
}

func (m *MemoryStore) UpsertDeviceSeat(_ context.Context, seat domain.DeviceSeat, maxDevices int) ([]domain.DeviceSeat, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	k := devKey(seat.Subject, seat.ProductID, seat.DeviceID)
	if existing, ok := m.devices[k]; ok {
		seat.CreatedAt = existing.CreatedAt
		m.devices[k] = seat
	} else {
		m.devices[k] = seat
	}

	var list []domain.DeviceSeat
	for _, d := range m.devices {
		if d.Subject == seat.Subject && d.ProductID == seat.ProductID {
			list = append(list, d)
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].LastSeenAt.After(list[j].LastSeenAt) })

	// Evict oldest seats beyond maxDevices.
	if maxDevices > 0 && len(list) > maxDevices {
		for _, evicted := range list[maxDevices:] {
			delete(m.devices, devKey(evicted.Subject, evicted.ProductID, evicted.DeviceID))
		}
		list = list[:maxDevices]
	}
	return list, nil
}

func (m *MemoryStore) ListDeviceSeats(_ context.Context, subject, productID string) ([]domain.DeviceSeat, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var list []domain.DeviceSeat
	for _, d := range m.devices {
		if d.Subject == subject && d.ProductID == productID {
			list = append(list, d)
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].LastSeenAt.After(list[j].LastSeenAt) })
	return list, nil
}

func (m *MemoryStore) DeleteDeviceSeat(_ context.Context, subject, productID, deviceID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.devices, devKey(subject, productID, deviceID))
	return nil
}

func (m *MemoryStore) ExpireSubscriptions(_ context.Context, now time.Time, limit int) ([]domain.Subscription, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var expired []domain.Subscription
	for k, s := range m.subs {
		if s.Status == domain.SubActive && !s.ExpiresAt.After(now) {
			s.Status = domain.SubExpired
			s.UpdatedAt = now
			m.subs[k] = s
			expired = append(expired, s)
			if limit > 0 && len(expired) >= limit {
				break
			}
		}
	}
	return expired, nil
}

func (m *MemoryStore) CloseExpiredPendingOrders(_ context.Context, now time.Time, limit int) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	closed := 0
	for k, o := range m.orders {
		if o.Status == domain.OrderPending && !o.ExpiresAt.After(now) {
			o.Status = domain.OrderClosed
			o.UpdatedAt = now
			m.orders[k] = o
			closed++
			if limit > 0 && closed >= limit {
				break
			}
		}
	}
	return closed, nil
}

func (m *MemoryStore) PruneStaleDeviceSeats(_ context.Context, cutoff time.Time, limit int) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	pruned := 0
	for k, d := range m.devices {
		if !d.LastSeenAt.After(cutoff) {
			delete(m.devices, k)
			pruned++
			if limit > 0 && pruned >= limit {
				break
			}
		}
	}
	return pruned, nil
}
