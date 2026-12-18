package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/shiguanglab/billing-service/internal/httpapi"
	"github.com/shiguanglab/billing-service/internal/service"
	"github.com/shiguanglab/billing-service/internal/store"
	"github.com/shiguanglab/billing-service/internal/token"
	"github.com/shiguanglab/billing-service/internal/worker"
)

func main() {
	addr := envOr("BILLING_ADDR", ":8085")
	kid := envOr("BILLING_KEY_ID", "sg-billing-ed25519-v1")
	privKey := os.Getenv("BILLING_ED25519_PRIVATE_KEY")
	webhookSecret := os.Getenv("BILLING_WEBHOOK_SECRET")
	internalToken := os.Getenv("BILLING_INTERNAL_TOKEN")

	signer, err := token.NewSigner(kid, privKey)
	if err != nil {
		log.Fatalf("init signer: %v", err)
	}
	if privKey == "" {
		log.Printf("billing-service: generated ephemeral Ed25519 key kid=%s pub=%s", signer.KeyID(), signer.PublicKeyBase64URL())
	}

	st := store.NewMemoryStore()
	svc := service.NewBillingService(st, signer, webhookSecret)
	srv := httpapi.NewServer(svc, signer, internalToken)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cleanup := worker.NewCleanupWorker(st, worker.CleanupConfig{
		SweepInterval:   time.Minute,
		DeviceInterval:  time.Hour,
		DeviceStaleDays: 30,
		BatchSize:       200,
	})
	go cleanup.Run(ctx)

	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}()

	log.Printf("billing-service listening on %s", addr)
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("server error: %v", err)
	}
}

func envOr(k, fallback string) string {
	if v := stringsTrim(os.Getenv(k)); v != "" {
		return v
	}
	return fallback
}

func stringsTrim(s string) string {
	for len(s) > 0 && (s[0] == ' ' || s[0] == '\t' || s[0] == '\n' || s[0] == '\r') {
		s = s[1:]
	}
	for len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\t' || s[len(s)-1] == '\n' || s[len(s)-1] == '\r') {
		s = s[:len(s)-1]
	}
	return s
}
