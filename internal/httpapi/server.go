package httpapi

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/shiguanglab/billing-service/internal/service"
	"github.com/shiguanglab/billing-service/internal/store"
	"github.com/shiguanglab/billing-service/internal/token"
)

// Server exposes HTTP endpoints for plans, orders, webhooks, desktop licenses, and internal entitlement queries.
type Server struct {
	svc           *service.BillingService
	signer        *token.Signer
	verifier      *rsaVerifier
	internalToken string
	mux           *http.ServeMux
}

// NewServer constructs an HTTP Server.
func NewServer(svc *service.BillingService, signer *token.Signer, internalToken string) *Server {
	s := &Server{
		svc:           svc,
		signer:        signer,
		verifier:      newRSAVerifier(),
		internalToken: internalToken,
		mux:           http.NewServeMux(),
	}
	s.routes()
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealth)
	s.mux.HandleFunc("GET /.well-known/billing-jwks.json", s.handleJWKS)
	s.mux.HandleFunc("GET /v1/plans", s.handleListPlans)
	s.mux.HandleFunc("POST /v1/orders", s.handleCreateOrder)
	s.mux.HandleFunc("GET /v1/orders/{id}", s.handleGetOrder)
	s.mux.HandleFunc("POST /v1/webhooks/{provider}", s.handleWebhook)
	s.mux.HandleFunc("POST /v1/entitlements/license", s.handleIssueLicense)
	s.mux.HandleFunc("GET /v1/trials", s.handleTrialStatus)
	s.mux.HandleFunc("POST /v1/trials", s.handleStartTrial)
	s.mux.HandleFunc("GET /v1/devices", s.handleListDevices)
	s.mux.HandleFunc("DELETE /v1/devices/{deviceId}", s.handleDeleteDevice)
	s.mux.HandleFunc("GET /internal/v1/entitlements/{subject}", s.handleInternalEntitlement)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleJWKS(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"keys": []map[string]string{
			{
				"kty": "OKP",
				"crv": "Ed25519",
				"alg": "EdDSA",
				"use": "sig",
				"kid": s.signer.KeyID(),
				"x":   s.signer.PublicKeyBase64URL(),
			},
		},
	})
}

func (s *Server) handleListPlans(w http.ResponseWriter, r *http.Request) {
	productID := strings.TrimSpace(r.URL.Query().Get("productId"))
	plans, err := s.svc.ListPlans(r.Context(), productID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"plans": plans})
}

func (s *Server) handleCreateOrder(w http.ResponseWriter, r *http.Request) {
	sub, err := s.verifier.extractSubject(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	var body struct {
		PlanID   string `json:"planId"`
		Provider string `json:"provider"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	order, err := s.svc.CreateOrder(r.Context(), sub, body.PlanID, body.Provider)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "plan not found")
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, order)
}

func (s *Server) handleGetOrder(w http.ResponseWriter, r *http.Request) {
	sub, err := s.verifier.extractSubject(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	orderID := r.PathValue("id")
	order, err := s.svc.GetOrder(r.Context(), sub, orderID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "order not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, order)
}

func (s *Server) handleWebhook(w http.ResponseWriter, r *http.Request) {
	provider := r.PathValue("provider")
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "read body failed")
		return
	}
	var payload struct {
		EventID       string `json:"eventId"`
		OrderID       string `json:"orderId"`
		ProviderTxnID string `json:"providerTxnId"`
	}
	if err := json.Unmarshal(rawBody, &payload); err != nil || payload.EventID == "" || payload.OrderID == "" {
		writeErr(w, http.StatusBadRequest, "invalid webhook payload")
		return
	}
	sig := r.Header.Get("X-Billing-Signature")
	order, sub, err := s.svc.ProcessWebhook(r.Context(), provider, payload.EventID, payload.OrderID, payload.ProviderTxnID, sig, rawBody)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrInvalidWebhookSignature):
			writeErr(w, http.StatusUnauthorized, err.Error())
		case errors.Is(err, store.ErrAlreadyProcessed):
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "idempotent": true, "order": order, "subscription": sub})
		case errors.Is(err, store.ErrNotFound):
			writeErr(w, http.StatusNotFound, "order not found")
		default:
			writeErr(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "order": order, "subscription": sub})
}

func (s *Server) handleIssueLicense(w http.ResponseWriter, r *http.Request) {
	sub, err := s.verifier.extractSubject(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	var body struct {
		ProductID  string `json:"productId"`
		DeviceID   string `json:"deviceId"`
		DeviceName string `json:"deviceName"`
		Platform   string `json:"platform"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if body.ProductID == "" {
		body.ProductID = "askable"
	}
	res, err := s.svc.IssueDesktopLicense(r.Context(), sub, body.ProductID, body.DeviceID, body.DeviceName, body.Platform)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleTrialStatus(w http.ResponseWriter, r *http.Request) {
	sub, err := s.verifier.extractSubject(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	productID := strings.TrimSpace(r.URL.Query().Get("productId"))
	if productID == "" {
		productID = "askable"
	}
	status, err := s.svc.GetTrialStatus(r.Context(), sub, productID, r.URL.Query().Get("deviceId"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleStartTrial(w http.ResponseWriter, r *http.Request) {
	sub, err := s.verifier.extractSubject(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	var body struct {
		ProductID  string `json:"productId"`
		DeviceID   string `json:"deviceId"`
		DeviceName string `json:"deviceName"`
		Platform   string `json:"platform"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if body.ProductID == "" {
		body.ProductID = "askable"
	}
	status, err := s.svc.StartTrial(r.Context(), sub, body.ProductID, body.DeviceID, body.DeviceName, body.Platform)
	if err != nil {
		var trialErr *service.TrialError
		if errors.As(err, &trialErr) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":      trialErr.Error(),
				"reason":     trialErr.Status.Reason,
				"reasonText": trialErr.Status.ReasonText,
				"trial":      trialErr.Status,
			})
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request) {
	sub, err := s.verifier.extractSubject(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	productID := strings.TrimSpace(r.URL.Query().Get("productId"))
	if productID == "" {
		productID = "askable"
	}
	devices, err := s.svc.ListDevices(r.Context(), sub, productID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": devices})
}

func (s *Server) handleDeleteDevice(w http.ResponseWriter, r *http.Request) {
	sub, err := s.verifier.extractSubject(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	productID := strings.TrimSpace(r.URL.Query().Get("productId"))
	if productID == "" {
		productID = "askable"
	}
	deviceID := r.PathValue("deviceId")
	if err := s.svc.RemoveDevice(r.Context(), sub, productID, deviceID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleInternalEntitlement(w http.ResponseWriter, r *http.Request) {
	got := r.Header.Get("X-SG-Billing-Internal-Token")
	if s.internalToken == "" || subtle.ConstantTimeCompare([]byte(got), []byte(s.internalToken)) != 1 {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	subject := r.PathValue("subject")
	productID := strings.TrimSpace(r.URL.Query().Get("productId"))
	if productID == "" {
		productID = "askable"
	}
	ent, err := s.svc.GetEffectiveEntitlement(r.Context(), subject, productID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ent)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}
