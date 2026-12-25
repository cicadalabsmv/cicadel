-- +goose Up
ALTER TABLE accounts_users ADD COLUMN staff boolean NOT NULL DEFAULT false, ADD COLUMN superuser boolean NOT NULL DEFAULT false;
CREATE TABLE accounts_impersonations (id bigserial PRIMARY KEY, actor_id bigint NOT NULL, actor_username text NOT NULL, target_id bigint NOT NULL, target_username text NOT NULL, reason text NOT NULL, started timestamptz NOT NULL DEFAULT now(), ended timestamptz);
CREATE INDEX accounts_impersonations_actor ON accounts_impersonations(actor_id);
CREATE INDEX accounts_impersonations_target ON accounts_impersonations(target_id);
ALTER TABLE accounts_sessions ADD COLUMN impersonation_id bigint REFERENCES accounts_impersonations ON DELETE CASCADE;
-- +goose Down
ALTER TABLE accounts_sessions DROP COLUMN impersonation_id;
DROP TABLE accounts_impersonations;
ALTER TABLE accounts_users DROP COLUMN superuser, DROP COLUMN staff;
