-- Track provider mode and payment code type per top-up order (Batch 1 P0)
ALTER TABLE topup_orders
    ADD COLUMN IF NOT EXISTS sandbox_mode TEXT NOT NULL DEFAULT 'local_mock'
        CHECK (sandbox_mode IN ('local_mock', 'sumopod_sandbox')),
    ADD COLUMN IF NOT EXISTS payment_code_type TEXT;

-- Backfill existing Sumopod sandbox orders accurately
UPDATE topup_orders
SET sandbox_mode = 'sumopod_sandbox',
    payment_code_type = COALESCE(NULLIF(payment_code_type, ''), 'QR_TEXT')
WHERE payment_link_url LIKE '%pay-sandbox.sumopod.com%'
  AND sandbox_mode <> 'sumopod_sandbox';

UPDATE topup_orders
SET payment_code_type = 'QRIS_EMV'
WHERE sandbox_mode = 'local_mock'
  AND (payment_code_type IS NULL OR payment_code_type = '');
