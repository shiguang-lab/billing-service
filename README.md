# Shiguang Billing Service

Go-based subscription, order, device-seat, and desktop license-token service for Askable and Shiguang products.

## Endpoints

| Method | Path | Auth | Description |
|---|---|---|---|
| `GET` | `/healthz` | Public | Health check |
| `GET` | `/.well-known/billing-jwks.json` | Public | Ed25519 public key set |
| `GET` | `/v1/plans?productId=askable` | Public | List active subscription plans |
| `POST` | `/v1/orders` | User JWT (`X-SG-Identity` or `Authorization: Bearer`) | Create pending payment order |
| `POST` | `/v1/webhooks/{provider}` | `X-Billing-Signature` (HMAC-SHA256) | Idempotent payment callback & subscription activation |
| `POST` | `/v1/entitlements/license` | User JWT | Bind `deviceId` (evicting oldest beyond `maxDevices`) and issue Ed25519 `license_token` |
| `GET` | `/v1/trials?productId=askable&deviceId=` | User JWT | Trial eligibility and active Pro trial for this account and device |
| `POST` | `/v1/trials` | User JWT | Start a one-time 30-day Pro trial bound to the account and hardware device |
| `GET` | `/v1/devices?productId=askable` | User JWT | List bound device seats |
| `DELETE` | `/v1/devices/{deviceId}?productId=askable` | User JWT | Revoke a device seat |
| `GET` | `/internal/v1/entitlements/{subject}` | `X-SG-Billing-Internal-Token` | Real-time entitlement lookup for `auth-service` |

## Scheduled Cleanup Worker

`internal/worker/cleanup.go` runs automatically in-process:
- Every `1m`: expires active subscriptions past `expires_at` and closes unpaid `pending` orders past 30m.
- Every `1h`: prunes device seats inactive for 30+ days.

Real-time checks (`GetEffectiveEntitlement`) also enforce `expires_at > now` immediately without waiting for the sweep.
