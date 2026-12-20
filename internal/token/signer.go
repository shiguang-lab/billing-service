package token

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"
)

const (
	Issuer          = "https://shiguanglab.com"
	DesktopAudience = "askable-desktop"
)

// LicenseClaims matches Askable's entitlement.LicenseClaims contract.
type LicenseClaims struct {
	Issuer        string         `json:"iss"`
	Audience      string         `json:"aud"`
	Subject       string         `json:"sub"`
	DeviceID      string         `json:"device_id,omitempty"`
	Plan          string         `json:"plan"`
	Source        string         `json:"source,omitempty"`
	PlanExpiresAt int64          `json:"plan_expires_at,omitempty"`
	Entitlements  []string       `json:"entitlements,omitempty"`
	Quotas        map[string]int `json:"quotas,omitempty"`
	IssuedAt      int64          `json:"iat"`
	ExpiresAt     int64          `json:"exp"`
}

// Signer signs Askable desktop license tokens with Ed25519 (EdDSA).
type Signer struct {
	kid  string
	priv ed25519.PrivateKey
	pub  ed25519.PublicKey
}

// NewSigner creates an Ed25519 Signer from a base64url-encoded 64-byte private key (or generates one if empty).
func NewSigner(kid, privBase64URL string) (*Signer, error) {
	if kid == "" {
		kid = "sg-billing-ed25519-v1"
	}
	if privBase64URL == "" {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		return &Signer{kid: kid, priv: priv, pub: pub}, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(privBase64URL)
	if err != nil || len(raw) != ed25519.PrivateKeySize {
		return nil, errors.New("invalid ed25519 private key")
	}
	priv := ed25519.PrivateKey(raw)
	pub := priv.Public().(ed25519.PublicKey)
	return &Signer{kid: kid, priv: priv, pub: pub}, nil
}

// KeyID returns the active key ID.
func (s *Signer) KeyID() string { return s.kid }

// PublicKeyBase64URL returns the raw Ed25519 public key encoded as base64url (for Askable DefaultPublicKeys).
func (s *Signer) PublicKeyBase64URL() string {
	return base64.RawURLEncoding.EncodeToString(s.pub)
}

// PublicKey returns the raw Ed25519 public key.
func (s *Signer) PublicKey() ed25519.PublicKey {
	return s.pub
}

// IssueLicenseToken signs a compact EdDSA JWT for the given claims.
func (s *Signer) IssueLicenseToken(claims LicenseClaims, now time.Time) (string, error) {
	if claims.Issuer == "" {
		claims.Issuer = Issuer
	}
	if claims.Audience == "" {
		claims.Audience = DesktopAudience
	}
	if claims.IssuedAt == 0 {
		claims.IssuedAt = now.Unix()
	}
	hdrBytes, err := json.Marshal(map[string]string{
		"alg": "EdDSA",
		"typ": "JWT",
		"kid": s.kid,
	})
	if err != nil {
		return "", err
	}
	payBytes, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hdrBytes) + "." + base64.RawURLEncoding.EncodeToString(payBytes)
	sig := ed25519.Sign(s.priv, []byte(signingInput))
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}
