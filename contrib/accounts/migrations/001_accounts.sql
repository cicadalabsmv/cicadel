-- +goose Up
CREATE TABLE accounts_users (id bigserial PRIMARY KEY, username text UNIQUE NOT NULL, password_hash text NOT NULL, active boolean NOT NULL DEFAULT true);
CREATE TABLE accounts_sessions (last_seen timestamptz NOT NULL DEFAULT now(), token text PRIMARY KEY, user_id bigint NOT NULL REFERENCES accounts_users ON DELETE CASCADE, expires timestamptz NOT NULL);
CREATE INDEX ON accounts_sessions(expires);
CREATE TABLE accounts_recovery (token text PRIMARY KEY, user_id bigint NOT NULL REFERENCES accounts_users ON DELETE CASCADE, expires timestamptz NOT NULL);
CREATE TABLE accounts_groups (id bigserial PRIMARY KEY, name text UNIQUE NOT NULL);
CREATE TABLE accounts_memberships (user_id bigint REFERENCES accounts_users ON DELETE CASCADE, group_id bigint REFERENCES accounts_groups ON DELETE CASCADE, PRIMARY KEY(user_id, group_id));
CREATE TABLE accounts_permissions (group_id bigint REFERENCES accounts_groups ON DELETE CASCADE, permission text NOT NULL, PRIMARY KEY(group_id, permission));
-- +goose Down
DROP TABLE accounts_permissions, accounts_memberships, accounts_groups, accounts_recovery, accounts_sessions, accounts_users;
