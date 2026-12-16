# KosmikPod — Backend API & Control Plane (Golang)

REST API backend, authentication service, PostgreSQL schema migrations, and infrastructure probes for the **KosmikPod** cloud container & AI gateway platform.

> Frontend repository: [`kosmikpod-deploy-container/frontend-react`](https://github.com/kosmikpod-deploy-container/frontend-react)

---

## Architecture & Engineering Highlights

- **Modular Monolith Structure:** Clean separation across `config`, `database`, `health`, and `auth` packages with dependency injection in `cmd/server/main.go`.
- **Stateless Auth + Stateful Revocation:** Issues HMAC-SHA256 JWTs (`HS256`) with unique `jti` claims, paired with a **Redis** revocation blacklist on logout and per-IP/email brute-force protection (5 failed attempts/minute).
- **Embedded SQL Migrations:** Uses Go `embed.FS` (`migrations/embed.go`) to apply PostgreSQL schemas automatically at startup without external migration tools.
- **Ledger-Ready Relational Schema:** `001_init.sql` enforces non-negative IDR balances (`CHECK (balance_idr >= 0)`) and indexes across `users`, `wallet_transactions`, `topup_orders`, `containers`, `ai_api_keys`, and `ai_usage_logs`.
- **Graceful Shutdown & Live Probes:** Handles `SIGINT`/`SIGTERM` cleanly and exposes `GET /health` probing PostgreSQL, Redis, and Docker Engine (`github.com/moby/moby/client`).

---

## Tech Stack

- **Language & Router:** Go 1.27, `github.com/go-chi/chi/v5`, `github.com/go-chi/cors`
- **Database & Cache:** PostgreSQL 16 (`github.com/jackc/pgx/v5/pgxpool`), Redis 7 (`github.com/redis/go-redis/v9`)
- **Security:** `bcrypt` password hashing (`golang.org/x/crypto`), JWT (`github.com/golang-jwt/jwt/v5`)
- **Container SDK:** `github.com/moby/moby/client`

---

## Implemented Endpoints

| Method | Endpoint | Auth | Description |
| :--- | :--- | :--- | :--- |
| `GET` | `/health` | Public | Reports live status of PostgreSQL, Redis, and Docker Engine |
| `POST` | `/api/auth/register` | Public | Registers user with `bcrypt` hash, `0` initial balance, returns JWT |
| `POST` | `/api/auth/login` | Public | Validates credentials with Redis rate limit, returns JWT |
| `POST` | `/api/auth/logout` | Bearer JWT | Revokes current JWT `jti` in Redis until expiration |
| `GET` | `/api/auth/me` | Bearer JWT | Returns current user profile and IDR balance |
| `GET` | `/api/wallet` | Bearer JWT | Returns current IDR balance, recent orders, and ledger mutations |
| `POST` | `/api/topups` | Bearer JWT | Creates pending QRIS top-up order (Sumopod Sandbox or local dev sim) |
| `GET` | `/api/topups/{orderID}` | Bearer JWT | Polls current top-up order status |
| `POST` | `/api/webhooks/sumopod-pay` | Svix / Token | Verifies raw-body signature and settles balance idempotently |

### Upcoming Modules (Roadmap)
- **Stage 4 — AI Gateway:** OpenAI-compatible `/v1/chat/completions` router with SHA-256 API key auth and token metering.
- **Stage 5 — Container Deployment:** Whitelisted Docker container provisioning, resource limits, and log streaming.

---

## Local Quickstart

```powershell
# 1. Start PostgreSQL 16 & Redis 7
docker compose up -d

# 2. Configure environment
copy .env.example .env

# 3. Run API server (applies migrations automatically)
go run ./cmd/server
```

Server listens on `http://localhost:8080`. Verify health: `GET http://localhost:8080/health`.

## Verification

```powershell
go vet ./...
go test -v ./...
go build ./cmd/server
```
