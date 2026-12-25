-- +goose Up
CREATE TABLE accounts_api_tokens (
 id text PRIMARY KEY,
 user_id bigint NOT NULL REFERENCES accounts_users(id) ON DELETE CASCADE,
 name text NOT NULL,
 scopes jsonb NOT NULL,
 secret_hash bytea NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 expires_at timestamptz,
 last_used_at timestamptz,
 revoked_at timestamptz
);
CREATE INDEX accounts_api_tokens_user_idx ON accounts_api_tokens(user_id);
CREATE INDEX accounts_api_tokens_expiry_idx ON accounts_api_tokens(expires_at) WHERE expires_at IS NOT NULL;
-- +goose Down
DROP TABLE accounts_api_tokens;
