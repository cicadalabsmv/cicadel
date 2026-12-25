-- +goose Up
CREATE TABLE accounts_browser_sessions (token text PRIMARY KEY, data bytea NOT NULL, expiry timestamptz NOT NULL);
CREATE INDEX accounts_browser_sessions_expiry ON accounts_browser_sessions(expiry);
-- +goose Down
DROP TABLE accounts_browser_sessions;
