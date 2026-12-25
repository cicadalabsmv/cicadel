-- +goose Up
ALTER TABLE accounts_users ADD COLUMN email_verified boolean NOT NULL DEFAULT true;
CREATE TABLE accounts_verifications (
 token text PRIMARY KEY,
 user_id bigint NOT NULL REFERENCES accounts_users ON DELETE CASCADE,
 purpose text NOT NULL,
 pending_email text NOT NULL DEFAULT '',
 expires timestamptz NOT NULL
);
CREATE INDEX accounts_verifications_expires ON accounts_verifications(expires);
CREATE UNIQUE INDEX accounts_verifications_pending_email ON accounts_verifications(lower(pending_email)) WHERE pending_email<>'';
-- +goose Down
DROP TABLE accounts_verifications;
ALTER TABLE accounts_users DROP COLUMN email_verified;
