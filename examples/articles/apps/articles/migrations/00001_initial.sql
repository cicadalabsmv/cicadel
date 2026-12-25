-- +goose Up
CREATE TABLE article_users (
 id BIGSERIAL PRIMARY KEY,
 username TEXT NOT NULL UNIQUE,
 password_hash TEXT NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE articles (
 id BIGSERIAL PRIMARY KEY,
 title TEXT NOT NULL,
 body TEXT NOT NULL,
 author_id BIGINT NOT NULL REFERENCES article_users(id),
 created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX articles_author_idx ON articles(author_id);
CREATE TABLE sessions (
 token TEXT PRIMARY KEY,
 data BYTEA NOT NULL,
 expiry TIMESTAMPTZ NOT NULL
);
CREATE INDEX sessions_expiry_idx ON sessions(expiry);
-- +goose Down
DROP TABLE sessions;
DROP TABLE articles;
DROP TABLE article_users;
