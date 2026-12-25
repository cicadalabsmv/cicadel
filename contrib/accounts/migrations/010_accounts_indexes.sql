-- +goose Up
CREATE INDEX accounts_sessions_user_id_last_seen_idx ON accounts_sessions (user_id, last_seen DESC);
CREATE INDEX accounts_sessions_last_seen_idx ON accounts_sessions (last_seen);
CREATE INDEX accounts_sessions_impersonation_id_idx ON accounts_sessions (impersonation_id) WHERE impersonation_id IS NOT NULL;
CREATE INDEX accounts_recovery_user_id_idx ON accounts_recovery (user_id);
CREATE INDEX accounts_recovery_expires_idx ON accounts_recovery (expires);
CREATE INDEX accounts_memberships_group_id_user_id_idx ON accounts_memberships (group_id, user_id);
CREATE INDEX accounts_verifications_user_id_purpose_idx ON accounts_verifications (user_id, purpose);
CREATE INDEX accounts_users_registration_expires_idx ON accounts_users (registration_expires) WHERE registration_expires IS NOT NULL AND NOT active AND NOT email_verified;
CREATE INDEX accounts_impersonations_open_idx ON accounts_impersonations (id) WHERE ended IS NULL;
CREATE INDEX accounts_permission_catalog_source_idx ON accounts_permission_catalog (source);
-- +goose Down
DROP INDEX accounts_permission_catalog_source_idx;
DROP INDEX accounts_impersonations_open_idx;
DROP INDEX accounts_users_registration_expires_idx;
DROP INDEX accounts_verifications_user_id_purpose_idx;
DROP INDEX accounts_memberships_group_id_user_id_idx;
DROP INDEX accounts_recovery_expires_idx;
DROP INDEX accounts_recovery_user_id_idx;
DROP INDEX accounts_sessions_impersonation_id_idx;
DROP INDEX accounts_sessions_last_seen_idx;
DROP INDEX accounts_sessions_user_id_last_seen_idx;
