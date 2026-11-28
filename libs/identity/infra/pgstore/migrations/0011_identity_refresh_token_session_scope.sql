-- 0011_identity_refresh_token_session_scope.sql: the merchant and the sign-in
-- time of a refresh-token family (phase 08, task 08.6; ADR-0005).
--
-- 0006 does not say which merchant a dashboard session is scoped to, so a
-- refresh could neither check the membership of that merchant again nor put
-- it back in the mid claim. It does not say when the password was proved
-- either, and a refresh must keep that auth_time: taking the row's created_at
-- would let every refresh satisfy step-up.
--
-- merchant_id is NULL for a platform session. A dashboard row written before
-- this migration also keeps NULL (nothing issued refresh tokens before 08.6);
-- the refresh use case refuses it and revokes its family. The CHECK only
-- forbids a merchant on a platform row, which every existing row satisfies;
-- the domain constructor requires one on a dashboard row.
--
-- auth_time of existing rows is backfilled with created_at before it becomes
-- NOT NULL.

BEGIN;

ALTER TABLE refresh_tokens
    ADD COLUMN merchant_id UUID REFERENCES merchants (id),
    ADD COLUMN auth_time   TIMESTAMPTZ,
    ADD CONSTRAINT refresh_tokens_platform_has_no_merchant
        CHECK (audience = 'iris-dashboard' OR merchant_id IS NULL);

UPDATE refresh_tokens SET auth_time = created_at WHERE auth_time IS NULL;

ALTER TABLE refresh_tokens ALTER COLUMN auth_time SET NOT NULL;

COMMIT;
