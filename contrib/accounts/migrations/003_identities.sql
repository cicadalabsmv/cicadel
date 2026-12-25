-- +goose Up
CREATE TABLE accounts_identities (
  id bigserial PRIMARY KEY,
  user_id bigint NOT NULL REFERENCES accounts_users ON DELETE CASCADE,
  provider text NOT NULL,
  subject text NOT NULL,
  email text NOT NULL DEFAULT '',
  email_verified boolean NOT NULL DEFAULT false,
  claims jsonb NOT NULL,
  created timestamptz NOT NULL DEFAULT now(),
  last_login timestamptz,
  UNIQUE (provider, subject)
);
CREATE INDEX accounts_identities_user ON accounts_identities(user_id);
-- +goose Down
DROP TABLE accounts_identities;
