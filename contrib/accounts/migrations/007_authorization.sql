-- +goose Up
CREATE TABLE accounts_user_permissions (
    user_id bigint NOT NULL REFERENCES accounts_users(id) ON DELETE CASCADE,
    permission text NOT NULL,
    PRIMARY KEY (user_id, permission)
);
CREATE TABLE accounts_permission_catalog (
    permission text PRIMARY KEY,
    source text NOT NULL,
    model text NOT NULL,
    action text NOT NULL
);
CREATE INDEX accounts_permissions_permission_idx ON accounts_permissions(permission);
CREATE TABLE accounts_grant_audit (
    id bigserial PRIMARY KEY,
    changed_at timestamptz NOT NULL DEFAULT now(),
    actor_id bigint,
    kind text NOT NULL,
    group_id bigint,
    user_id bigint,
    permission text NOT NULL DEFAULT '',
    added boolean NOT NULL
);
-- +goose Down
DROP TABLE accounts_grant_audit, accounts_permission_catalog, accounts_user_permissions;
DROP INDEX accounts_permissions_permission_idx;
