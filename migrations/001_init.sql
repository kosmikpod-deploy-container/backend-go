-- KOSMIKPOD Initial Schema (Tahap 1)

CREATE EXTENSION IF NOT EXISTS pgcrypto;

-- 1. Pengguna & Saldo IDR
CREATE TABLE IF NOT EXISTS users (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name          TEXT NOT NULL,
    email         TEXT UNIQUE NOT NULL,
    password_hash TEXT NOT NULL,
    balance_idr   BIGINT NOT NULL DEFAULT 0 CHECK (balance_idr >= 0),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 2. Buku Besar Mutasi Saldo
CREATE TABLE IF NOT EXISTS wallet_transactions (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id       UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    type          TEXT NOT NULL CHECK (type IN ('credit', 'debit')),
    source        TEXT NOT NULL CHECK (source IN ('topup', 'container', 'ai', 'refund')),
    amount_idr    BIGINT NOT NULL CHECK (amount_idr > 0),
    balance_after BIGINT NOT NULL CHECK (balance_after >= 0),
    reference_id  TEXT,
    description   TEXT,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_wallet_tx_user_created
    ON wallet_transactions (user_id, created_at DESC);

-- 3. Order Top-Up QRIS Sandbox
CREATE TABLE IF NOT EXISTS topup_orders (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id          UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    order_id         TEXT UNIQUE NOT NULL,
    amount_idr       BIGINT NOT NULL CHECK (amount_idr > 0),
    status           TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'paid', 'failed', 'expired')),
    payment_link_url TEXT,
    payment_code     TEXT,
    paid_at          TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_topup_orders_user_created
    ON topup_orders (user_id, created_at DESC);

-- 4. Container Milik User
CREATE TABLE IF NOT EXISTS containers (
    id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id             UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name                TEXT NOT NULL,
    template_id         TEXT NOT NULL,
    image               TEXT NOT NULL,
    docker_container_id TEXT UNIQUE,
    host_port           INT,
    public_url          TEXT,
    status              TEXT NOT NULL DEFAULT 'creating',
    cost_idr            BIGINT NOT NULL CHECK (cost_idr >= 0),
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_containers_user_created
    ON containers (user_id, created_at DESC);

-- 5. API Key Layanan AI
CREATE TABLE IF NOT EXISTS ai_api_keys (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    key_prefix TEXT NOT NULL,
    key_hash   TEXT UNIQUE NOT NULL,
    is_active  BOOLEAN NOT NULL DEFAULT true,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_ai_api_keys_user
    ON ai_api_keys (user_id, created_at DESC);

-- 6. Log Pemakaian AI Gateway
CREATE TABLE IF NOT EXISTS ai_usage_logs (
    id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id           UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    api_key_id        UUID REFERENCES ai_api_keys(id) ON DELETE SET NULL,
    model             TEXT NOT NULL,
    upstream_provider TEXT NOT NULL,
    prompt_tokens     INT NOT NULL DEFAULT 0,
    completion_tokens INT NOT NULL DEFAULT 0,
    cost_idr          BIGINT NOT NULL DEFAULT 0,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_ai_usage_user_created
    ON ai_usage_logs (user_id, created_at DESC);
