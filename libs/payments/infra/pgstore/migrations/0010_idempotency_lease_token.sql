-- 0010_idempotency_lease_token.sql: fence idempotency reservations with a
-- lease token.
--
-- A reservation (response_status = 0) older than the lease TTL can be taken
-- over by a new request. lease_token identifies the request that holds the
-- reservation: Complete and Release match it, so a holder whose lease was
-- taken over can neither overwrite the new holder's response nor delete its
-- reservation. created_at is the start of the current lease.
--
-- Additive only. The column is nullable: completed records keep whatever token
-- they had, and rows written before this migration have none. A reservation
-- with no token can no longer be completed or released by the new code; it is
-- taken over once its lease expires, which sets a token. The row-level
-- security policy of 0005 covers the new column, and iris_app keeps its
-- table-level DML grants, which include it.

ALTER TABLE idempotency_records ADD COLUMN lease_token UUID;
