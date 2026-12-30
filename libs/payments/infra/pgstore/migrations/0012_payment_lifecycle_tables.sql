-- 0012_payment_lifecycle_tables.sql: the payment lifecycle schema (phase 11,
-- task 11.3; to-be section 8.2).
--
-- Expand step of plan decision D1: the old statuses and the code that writes
-- them keep working. 0013 moves the rows to the new statuses and narrows the
-- check.
--
-- This file changes no existing row with a data statement, on purpose.
-- iris_migrator is subject to the forced row-level security of
-- payment_intents, so an UPDATE here would match zero rows and report success.
-- Existing rows get their values from column defaults: capture_method 'manual'
-- (every one was captured by hand), review_mode 'merchant', amounts 0, and
-- updated_at the time of this migration. A row that is already 'captured'
-- keeps amount_captured = 0 until 0013 backfills it.
--
-- Left to later phases: client_secret_hash and checkout_session_id (phase 15),
-- card_brand and card_last4 (phase 14).

BEGIN;

-- ---------------------------------------------------------------------------
-- payment_intents
-- ---------------------------------------------------------------------------

-- Payments trusts the authenticated principal; contexts share no tables.
ALTER TABLE payment_intents DROP CONSTRAINT payment_intents_merchant_id_fkey;

ALTER TABLE payment_intents
    ALTER COLUMN card_token DROP NOT NULL,
    ADD COLUMN capture_method      TEXT        NOT NULL DEFAULT 'manual'
        CONSTRAINT payment_intents_capture_method_check
        CHECK (capture_method IN ('automatic','manual')),
    ADD COLUMN review_mode         TEXT        NOT NULL DEFAULT 'merchant'
        CONSTRAINT payment_intents_review_mode_check
        CHECK (review_mode IN ('merchant','platform')),
    ADD COLUMN card_fingerprint    TEXT,
    ADD COLUMN risk_decision       TEXT
        CONSTRAINT payment_intents_risk_decision_check
        CHECK (risk_decision IN ('APPROVE','REVIEW','REJECT')),
    ADD COLUMN risk_score          NUMERIC
        CONSTRAINT payment_intents_risk_score_check
        CHECK (risk_score BETWEEN 0 AND 100),
    ADD COLUMN risk_reasons        JSONB,
    ADD COLUMN risk_assessment_id  UUID,
    ADD COLUMN acquirer_ref        TEXT,
    ADD COLUMN cancellation_reason TEXT,
    ADD COLUMN amount_captured     BIGINT      NOT NULL DEFAULT 0,
    ADD COLUMN amount_refunded     BIGINT      NOT NULL DEFAULT 0,
    ADD COLUMN updated_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    ADD COLUMN canceled_at         TIMESTAMPTZ,
    ADD COLUMN expires_at          TIMESTAMPTZ;

ALTER TABLE payment_intents DROP CONSTRAINT payment_intents_status_check;
ALTER TABLE payment_intents
    ADD CONSTRAINT payment_intents_status_check CHECK (status IN (
        -- until 0013
        'pending','authorized','captured','refunded',
        -- to-be section 6.1
        'requires_payment_method','processing','requires_review',
        'requires_capture','succeeded','failed','canceled'
    )),
    ADD CONSTRAINT payment_intents_amounts_within_bounds
        CHECK (0 <= amount_refunded AND amount_refunded <= amount_captured AND amount_captured <= amount_cents),
    ADD CONSTRAINT payment_intents_cancellation_reason_only_when_canceled
        CHECK (cancellation_reason IS NULL OR status = 'canceled'),
    -- Target of the child foreign keys below. Including the merchant means a
    -- child row cannot point to another merchant's intent, even when it is
    -- written by a role that bypasses row-level security.
    ADD CONSTRAINT payment_intents_merchant_id_id_key UNIQUE (merchant_id, id);

-- ---------------------------------------------------------------------------
-- New tables. merchant_id never references identity's tables.
-- ---------------------------------------------------------------------------

-- A merchant without a row has the defaults below.
CREATE TABLE payment_settings (
    merchant_id             UUID        PRIMARY KEY,
    capture_method          TEXT        NOT NULL DEFAULT 'automatic'
                                        CHECK (capture_method IN ('automatic','manual')),
    authorization_ttl_hours INT         NOT NULL DEFAULT 168
                                        CHECK (authorization_ttl_hours BETWEEN 1 AND 168),
    review_mode             TEXT        NOT NULL DEFAULT 'merchant'
                                        CHECK (review_mode IN ('merchant','platform')),
    review_timeout_hours    INT         NOT NULL DEFAULT 72,
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- A review must end while the authorization still holds.
    CONSTRAINT payment_settings_review_timeout_below_ttl
        CHECK (review_timeout_hours >= 1 AND review_timeout_hours < authorization_ttl_hours)
);

-- One row per acquirer call, committed before the call (D3). The id is the
-- acquirer idempotency key. claimed_at is when a request last took the attempt
-- over; a stale claim can be resumed.
CREATE TABLE payment_attempts (
    id                UUID        PRIMARY KEY,
    merchant_id       UUID        NOT NULL,
    payment_intent_id UUID        NOT NULL,
    kind              TEXT        NOT NULL CHECK (kind IN ('authorize','capture','void','refund')),
    status            TEXT        NOT NULL CHECK (status IN ('pending','succeeded','failed','unknown')),
    acquirer_ref      TEXT,
    response_code     TEXT,
    latency_ms        INT         CHECK (latency_ms >= 0),
    claimed_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at      TIMESTAMPTZ,
    CONSTRAINT payment_attempts_payment_intent_fkey
        FOREIGN KEY (merchant_id, payment_intent_id)
        REFERENCES payment_intents (merchant_id, id) ON DELETE RESTRICT
);

CREATE INDEX payment_attempts_intent_idx
    ON payment_attempts (merchant_id, payment_intent_id, created_at);

-- One acquirer operation at a time per intent (D3): capture, cancel, review
-- and refund exclude each other.
CREATE UNIQUE INDEX payment_attempts_one_open_per_intent_idx
    ON payment_attempts (payment_intent_id)
    WHERE status IN ('pending','unknown');

CREATE TABLE refunds (
    id                UUID        PRIMARY KEY,
    merchant_id       UUID        NOT NULL,
    payment_intent_id UUID        NOT NULL,
    amount_cents      BIGINT      NOT NULL CHECK (amount_cents > 0),
    reason            TEXT,
    status            TEXT        NOT NULL CHECK (status IN ('pending','succeeded','failed')),
    actor_type        TEXT        NOT NULL,
    actor_id          TEXT        NOT NULL,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT refunds_payment_intent_fkey
        FOREIGN KEY (merchant_id, payment_intent_id)
        REFERENCES payment_intents (merchant_id, id) ON DELETE RESTRICT
);

CREATE INDEX refunds_intent_idx
    ON refunds (merchant_id, payment_intent_id, created_at);

-- At most one review per intent. mode is a copy, so a later settings change
-- does not move an open review to another reviewer.
CREATE TABLE reviews (
    payment_intent_id      UUID        PRIMARY KEY,
    merchant_id            UUID        NOT NULL,
    mode                   TEXT        NOT NULL CHECK (mode IN ('merchant','platform')),
    status                 TEXT        NOT NULL CHECK (status IN ('open','approved','rejected','expired')),
    risk_score             NUMERIC     CHECK (risk_score BETWEEN 0 AND 100),
    risk_reasons           JSONB,
    note                   TEXT,
    resolved_by_actor_type TEXT,
    resolved_by_actor_id   TEXT,
    opened_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
    due_at                 TIMESTAMPTZ NOT NULL,
    resolved_at            TIMESTAMPTZ,
    CONSTRAINT reviews_payment_intent_fkey
        FOREIGN KEY (merchant_id, payment_intent_id)
        REFERENCES payment_intents (merchant_id, id) ON DELETE RESTRICT
);

-- The history of an intent, append-only. from_status is NULL on creation.
-- Actor ids have no foreign key: history must outlive what it names.
CREATE TABLE payment_intent_events (
    id                BIGINT      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    merchant_id       UUID        NOT NULL,
    payment_intent_id UUID        NOT NULL,
    type              TEXT        NOT NULL,
    from_status       TEXT,
    to_status         TEXT        NOT NULL,
    actor_type        TEXT        NOT NULL,
    actor_id          TEXT        NOT NULL,
    request_id        TEXT,
    data              JSONB       NOT NULL DEFAULT '{}'::jsonb,
    occurred_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT payment_intent_events_payment_intent_fkey
        FOREIGN KEY (merchant_id, payment_intent_id)
        REFERENCES payment_intents (merchant_id, id) ON DELETE RESTRICT
);

CREATE INDEX payment_intent_events_intent_idx
    ON payment_intent_events (merchant_id, payment_intent_id, id);

-- ---------------------------------------------------------------------------
-- Row-level security: the 0005 policy on every new table. iris_worker and
-- iris_platform read across merchants through BYPASSRLS, not a policy.
-- ---------------------------------------------------------------------------

ALTER TABLE payment_settings ENABLE ROW LEVEL SECURITY;
ALTER TABLE payment_settings FORCE ROW LEVEL SECURITY;
CREATE POLICY payment_settings_merchant_isolation ON payment_settings
    USING (merchant_id = NULLIF(current_setting('app.merchant_id', true), '')::uuid)
    WITH CHECK (merchant_id = NULLIF(current_setting('app.merchant_id', true), '')::uuid);

ALTER TABLE payment_attempts ENABLE ROW LEVEL SECURITY;
ALTER TABLE payment_attempts FORCE ROW LEVEL SECURITY;
CREATE POLICY payment_attempts_merchant_isolation ON payment_attempts
    USING (merchant_id = NULLIF(current_setting('app.merchant_id', true), '')::uuid)
    WITH CHECK (merchant_id = NULLIF(current_setting('app.merchant_id', true), '')::uuid);

ALTER TABLE refunds ENABLE ROW LEVEL SECURITY;
ALTER TABLE refunds FORCE ROW LEVEL SECURITY;
CREATE POLICY refunds_merchant_isolation ON refunds
    USING (merchant_id = NULLIF(current_setting('app.merchant_id', true), '')::uuid)
    WITH CHECK (merchant_id = NULLIF(current_setting('app.merchant_id', true), '')::uuid);

ALTER TABLE reviews ENABLE ROW LEVEL SECURITY;
ALTER TABLE reviews FORCE ROW LEVEL SECURITY;
CREATE POLICY reviews_merchant_isolation ON reviews
    USING (merchant_id = NULLIF(current_setting('app.merchant_id', true), '')::uuid)
    WITH CHECK (merchant_id = NULLIF(current_setting('app.merchant_id', true), '')::uuid);

ALTER TABLE payment_intent_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE payment_intent_events FORCE ROW LEVEL SECURITY;
CREATE POLICY payment_intent_events_merchant_isolation ON payment_intent_events
    USING (merchant_id = NULLIF(current_setting('app.merchant_id', true), '')::uuid)
    WITH CHECK (merchant_id = NULLIF(current_setting('app.merchant_id', true), '')::uuid);

-- ---------------------------------------------------------------------------
-- Privileges. The default privileges of 10-roles.sh already give iris_app and
-- iris_worker DML on the new tables, and iris_platform SELECT. History is
-- append-only, so UPDATE and DELETE are revoked there, with the guard of 0009:
-- a database without 10-roles.sh (the go-libs CI job) has neither role, and one
-- role without the other is a broken setup.
-- ---------------------------------------------------------------------------

DO $$
DECLARE
    service_roles INT;
BEGIN
    SELECT count(*) INTO service_roles
      FROM pg_roles
     WHERE rolname IN ('iris_app', 'iris_worker');

    IF service_roles = 2 THEN
        REVOKE UPDATE, DELETE ON payment_intent_events FROM iris_app, iris_worker;
    ELSIF service_roles = 1 THEN
        RAISE EXCEPTION 'payment_intent_events: iris_app and iris_worker must both exist (10-roles.sh) or both be absent';
    END IF;
END
$$;

-- ---------------------------------------------------------------------------
-- Outbox order. created_at defaults to now(), which is the same for every row
-- of one transaction, so it cannot order 'authorized' before 'captured'. The
-- relay orders by (created_at, seq).
-- ---------------------------------------------------------------------------

ALTER TABLE outbox_messages ADD COLUMN seq BIGINT GENERATED ALWAYS AS IDENTITY;

COMMIT;
