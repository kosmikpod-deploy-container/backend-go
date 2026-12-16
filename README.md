# KosmikPod — Backend API & Control Plane (Golang)

[![Backend Go CI](https://github.com/kosmikpod-deploy-container/backend-go/actions/workflows/ci.yml/badge.svg)](https://github.com/kosmikpod-deploy-container/backend-go/actions/workflows/ci.yml)

Production-structured REST API, OpenAI-compatible AI Gateway, atomic IDR ledger, and Docker SDK container orchestrator powering the **KosmikPod** cloud platform.

> **Frontend Repository:** [`kosmikpod-deploy-container/frontend-react`](https://github.com/kosmikpod-deploy-container/frontend-react)
> **Organization Profile:** [`kosmikpod-deploy-container`](https://github.com/kosmikpod-deploy-container)

---

## Key Engineering Highlights (Stages 0–5 Complete)

- **Modular Monolith with Explicit Interfaces:** Clean package boundaries across `config`, `database`, `health`, `auth`, `admin`, `wallet`, `ai`, and `containers`, dependency-injected in [`cmd/server/main.go`](cmd/server/main.go) for straightforward unit testing with mocks.
- **Stateless JWT + Stateful Redis Revocation & Rate Limiting:** HMAC-SHA256 tokens (`HS256`) carry unique `jti` and `role` claims, paired with Redis session blacklisting on logout and per-IP/email login throttling (5 attempts/minute).
- **Role-Based Access Control (RBAC) & Idempotent Seeding:** Middleware-enforced `admin` vs `user` separation (`002_user_roles.sql`, `RequireAdmin`) and optional transactional demo account seeding (`SEED_DEMO_ACCOUNTS`).
- **Atomic IDR Wallet & Webhook Idempotency:** PostgreSQL row-level locking (`SELECT ... FOR UPDATE`), `CHECK (balance_idr >= 0)` balance constraints, double-entry ledger auditing (`wallet_transactions`), Svix HMAC / Bearer webhook signature verification (`POST /api/webhooks/sumopod-pay`), and local sandbox simulation when `SUMOPOD_PAY_API_KEY` is unset.
- **OpenAI-Compatible Multi-Provider AI Gateway (`/v1/*`):**
  - Issues hashed `sk-kosmik-*` API keys (SHA-256 at rest; plaintext returned once on creation).
  - Routes completions seamlessly to **Groq**, **Google Gemini** (`/v1beta/openai/chat/completions`), or **OpenRouter**, with automatic `local_mock` development fallback when upstream keys are omitted.
  - Pre-checks wallet balance before calling upstream LLMs (`402 Payment Required` fail-fast) and commits `ai_usage_logs` + `wallet.DebitTx` inside a single ACID transaction.
- **Hardened Docker SDK Orchestrator (`/api/containers/*`):**
  - Provisions containers via `github.com/moby/moby/client` strictly from whitelisted blueprints (`whoami`, `nginx`, `redis`, `n8n`).
  - Applies container isolation (`no-new-privileges:true`, CPU NanoCPUs, Memory + Swap caps, PIDs limit) and binds ephemeral `127.0.0.1:0` host ports to prevent collision races.
  - **Compensating Auto-Refund Saga:** Pre-debits wallet on deployment reservation and automatically credits a `'refund'` transaction if Docker provisioning fails.
  - Supports container lifecycle (`Start`, `Stop`, `Delete`), live Docker state reconciliation, and demultiplexed `stdcopy.StdCopy` stdout/stderr log retrieval.
- **Embedded Migrations & Graceful Shutdown:** Embeds SQL schemas via Go `embed.FS` (`migrations/embed.go`) and handles `SIGINT`/`SIGTERM` cleanly alongside live `/health` probes across PostgreSQL, Redis, and Docker Engine.

---

## System Architecture

```text
  [React SPA / OpenAI SDK / cURL]
                 |
                 v
        [backend-go (Chi v5)]
         ├── /api/auth/*        -> JWT HS256 + bcrypt + Redis Blacklist & Rate Limit
         ├── /api/admin/*       -> RBAC Platform Overview (Admin only)
         ├── /api/wallet &      -> ACID Ledger + Sumopod QRIS Sandbox + Webhook
         │   /api/topups
         ├── /v1/* & /api/ai/*  -> SHA-256 sk-kosmik-* Auth -> Groq / Gemini / OpenRouter
         └── /api/containers/*  -> Whitelisted Docker SDK + Cgroup Caps + Auto-Refund Saga
                 |                    |                    |
                 v                    v                    v
          [PostgreSQL 16]         [Redis 7]        [Docker Engine]
```

---

## Tech Stack

- **Language & HTTP Router:** Go 1.27, `github.com/go-chi/chi/v5`, `github.com/go-chi/cors`
- **Database & Cache:** PostgreSQL 16 (`github.com/jackc/pgx/v5/pgxpool`), Redis 7 (`github.com/redis/go-redis/v9`)
- **Security:** `bcrypt` (`golang.org/x/crypto`), JWT (`github.com/golang-jwt/jwt/v5`), SHA-256 API key hashing, Svix HMAC verification
- **Container Orchestration:** Official Moby SDK (`github.com/moby/moby/client`, `stdcopy`)

---

## API Reference

### Infrastructure & Authentication
| Method | Endpoint | Auth | Description |
| :--- | :--- | :--- | :--- |
| `GET` | `/health` | Public | Live connectivity probe for PostgreSQL, Redis, and Docker Engine |
| `POST` | `/api/auth/register` | Public | Register account (`bcrypt`, `user` role, `0` initial IDR balance) + JWT |
| `POST` | `/api/auth/login` | Public | Login with Redis brute-force protection + JWT |
| `POST` | `/api/auth/logout` | Bearer JWT | Blacklist JWT `jti` in Redis until natural expiry |
| `GET` | `/api/auth/me` | Bearer JWT | Current user profile, role, and IDR balance |
| `GET` | `/api/admin/overview` | Bearer JWT (`admin`) | Cross-account platform KPIs, users list, and recent orders |

### Wallet & QRIS Billing
| Method | Endpoint | Auth | Description |
| :--- | :--- | :--- | :--- |
| `GET` | `/api/wallet` | Bearer JWT | Balance summary, recent top-up orders, and ledger transactions |
| `POST` | `/api/topups` | Bearer JWT | Create QRIS invoice (Sumopod Managed Payment Sandbox or local dev mock) |
| `GET` | `/api/topups/{orderID}` | Bearer JWT | Poll order status |
| `POST` | `/api/topups/{orderID}/simulate-paid` | Bearer JWT | Local development payment simulator (active when `SUMOPOD_PAY_API_KEY` empty) |
| `POST` | `/api/webhooks/sumopod-pay` | Svix / Token | Raw-body signature verification + idempotent order settlement |

### OpenAI-Compatible AI Gateway (`/v1/*` & `/api/ai/*`)
| Method | Endpoint | Auth | Description |
| :--- | :--- | :--- | :--- |
| `GET` | `/v1/models` | Public | OpenAI-formatted model catalog with IDR pricing & upstream readiness |
| `POST` | `/v1/chat/completions` | `Bearer sk-kosmik-*` | OpenAI Chat Completions proxy with atomic per-token IDR wallet debit |
| `GET` | `/api/ai/overview` | Bearer JWT | AI models catalog, user API keys, usage logs, and spend metrics |
| `POST` | `/api/ai/keys` | Bearer JWT | Generate `sk-kosmik-*` API key (plaintext shown once; SHA-256 stored) |
| `DELETE` | `/api/ai/keys/{keyID}` | Bearer JWT | Revoke owned API key immediately |
| `POST` | `/api/ai/chat` | Bearer JWT | Dashboard Chat Playground completion endpoint |

### Container Orchestrator (`/api/containers/*`)
| Method | Endpoint | Auth | Description |
| :--- | :--- | :--- | :--- |
| `GET` | `/api/containers/overview` | Bearer JWT | Docker Engine status, curated templates, reconciled containers & stats |
| `POST` | `/api/containers` | Bearer JWT | Debit wallet, deploy Docker container from blueprint, auto-refund if failed |
| `POST` | `/api/containers/{id}/start` | Bearer JWT | Start stopped container and sync updated host port |
| `POST` | `/api/containers/{id}/stop` | Bearer JWT | Gracefully stop running container |
| `GET` | `/api/containers/{id}/logs` | Bearer JWT | Fetch demultiplexed stdout/stderr container logs |
| `DELETE` | `/api/containers/{id}` | Bearer JWT | Destroy Docker container + volumes and remove record |

---

## Local Quickstart

```powershell
# 1. Start PostgreSQL 16 & Redis 7
docker compose up -d

# 2. Configure environment variables
copy .env.example .env

# 3. Run backend API (applies embedded SQL migrations & seeds demo accounts if enabled)
go run ./cmd/server
```

Server runs at `http://localhost:8080`.
Default development demo accounts (controlled via `SEED_DEMO_ACCOUNTS=true` in `.env`):
- **Admin:** `admin@kosmikpod.dev` / `AdminKosmik123!` (Rp 500.000)
- **User:** `user@kosmikpod.dev` / `UserKosmik123!` (Rp 100.000)

---

## Verification & CI

```powershell
go vet ./...
go test -v ./...
go build ./cmd/server
```

GitHub Actions workflow ([`.github/workflows/ci.yml`](.github/workflows/ci.yml)) executes `go vet`, `go test`, and `go build` automatically on every push and pull request to `main`.
