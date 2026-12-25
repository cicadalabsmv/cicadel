-- +goose Up
ALTER TABLE accounts_users ADD COLUMN registration_expires timestamptz;
ALTER TABLE accounts_verifications ADD COLUMN password_hash text NOT NULL DEFAULT '';
-- +goose Down
ALTER TABLE accounts_verifications DROP COLUMN password_hash;
ALTER TABLE accounts_users DROP COLUMN registration_expires;
