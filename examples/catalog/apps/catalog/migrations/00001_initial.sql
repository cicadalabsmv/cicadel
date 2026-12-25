-- +goose Up
CREATE TABLE catalog_categories (id BIGSERIAL PRIMARY KEY, name TEXT NOT NULL UNIQUE);
CREATE TABLE catalog_products (id BIGSERIAL PRIMARY KEY, name TEXT NOT NULL, price_cents BIGINT NOT NULL CHECK (price_cents >= 0), category_id BIGINT NOT NULL REFERENCES catalog_categories(id));
CREATE INDEX catalog_product_category_idx ON catalog_products(category_id);
CREATE TABLE catalog_sessions (token TEXT PRIMARY KEY, data BYTEA NOT NULL, expiry TIMESTAMPTZ NOT NULL);
CREATE INDEX catalog_sessions_expiry_idx ON catalog_sessions(expiry);
-- +goose Down
DROP TABLE catalog_sessions;
DROP TABLE catalog_products;
DROP TABLE catalog_categories;
