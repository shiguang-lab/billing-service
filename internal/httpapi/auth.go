package httpapi

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"strings"
	"time"
)

// DefaultShiguangRSAPublicJWK is the production auth-service RS256 public key (sg-auth-2026-01).
const DefaultShiguangRSAPublicJWK = `{"alg":"RS256","e":"AQAB","kid":"sg-auth-2026-01","kty":"RSA","n":"oilY6k8PNLkDIAtApyKSu7m7TXhnbdS81lfE6jtgoS1Syqzf8e9BOwLtxDl1VuKqV2fdFCW1-RNCWoAzFj7NN2hLu5XVPoAdfjgMN2iXODWwyMhSiCpIHa6M98A7UkRHezy5tJIkttcqNVD5Sziv1kJyKzVYKfADnnY1w65mHt12JKeJtx7ze9G57B_HcXzDWe21gxkc1QOyUpJVIl_su-v3MR3puxdDYD5M0UNCSryfUia4w80Hq8aN4A5FVpyHn-42VJ2B6XxO0KjfU2eELkb2jk1B9P75Qnd64HEwbSp_GjiIzZD1dTPlvQVcyjXqK8KkqnGcjH0dDYUr6qbRewpt7SrneCBq1AQ6Svc9jiyyrEVfcTH90VWsZEluKdrXrmKzz8VtvD5fiFfMSkHq-Ur6S92Knb8lEdItAatqaLNo5NA4hKhUIh7tNOHnEaaeVsqVVQL6QTzesSAgePylrIk0ijTFekyhScOoJUrdU2hTgEtUWCwPK7G1xYX0VGaL","use":"sig"}`

type rsaVerifier struct {
	keys map[string]*rsa.PublicKey
}

type jwkItem struct {
	Kid string `json:"kid"`
	N   string `json:"n"`
	E   string `json:"e"`
}

func newRSAVerifier() *rsaVerifier {
	v := &rsaVerifier{keys: make(map[string]*rsa.PublicKey)}
	var item jwkItem
	if err := json.Unmarshal([]byte(DefaultShiguangRSAPublicJWK), &item); err == nil && item.Kid != "" {
		if pub, err := parseRSA(item); err == nil {
			v.keys[item.Kid] = pub
		}
	}
	return v
}

func parseRSA(item jwkItem) (*rsa.PublicKey, error) {
	nb, err := base64.RawURLEncoding.DecodeString(item.N)
	if err != nil || len(nb) == 0 {
		return nil, errors.New("bad rsa n")
	}
	eb, err := base64.RawURLEncoding.DecodeString(item.E)
	if err != nil || len(eb) == 0 {
		return nil, errors.New("bad rsa e")
	}
	var e int
	for _, b := range eb {
		e = (e << 8) | int(b)
	}
	return &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: e}, nil
}

func (v *rsaVerifier) extractSubject(r *http.Request) (string, error) {
	if raw := strings.TrimSpace(r.Header.Get("X-SG-Identity")); raw != "" {
		return v.verifyJWT(raw)
	}
	if authz := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(strings.ToLower(authz), "bearer ") {
		tok := strings.TrimSpace(authz[7:])
		return v.verifyJWT(tok)
	}
	return "", errors.New("missing authentication token")
}

func (v *rsaVerifier) verifyJWT(tok string) (string, error) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return "", errors.New("invalid jwt")
	}
	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", err
	}
	var hdr struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil {
		return "", err
	}
	if strings.ToUpper(hdr.Alg) != "RS256" {
		return "", errors.New("unsupported jwt alg")
	}
	pub, ok := v.keys[hdr.Kid]
	if !ok || pub == nil {
		return "", errors.New("unknown jwt kid")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig); err != nil {
		return "", errors.New("invalid jwt signature")
	}
	payBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", err
	}
	var claims struct {
		Issuer  string `json:"iss"`
		Subject string `json:"sub"`
		Exp     int64  `json:"exp"`
	}
	if err := json.Unmarshal(payBytes, &claims); err != nil {
		return "", err
	}
	if claims.Issuer != "https://shiguanglab.com" || claims.Subject == "" {
		return "", errors.New("invalid claims")
	}
	if claims.Exp <= 0 || time.Now().Unix() > claims.Exp {
		return "", errors.New("token expired")
	}
	return claims.Subject, nil
}
