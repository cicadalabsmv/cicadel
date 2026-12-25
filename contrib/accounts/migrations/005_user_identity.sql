-- +goose Up
-- Usernames that differ only by case or surrounding space were valid before
-- this migration and remain so: the normalized username index is not unique.
-- Services with CaseInsensitiveUsernames enforce case-folded uniqueness for
-- new accounts. No account is renamed or merged.
ALTER TABLE accounts_users
 ADD COLUMN email text NOT NULL DEFAULT '',
 ADD COLUMN first_name text NOT NULL DEFAULT '',
 ADD COLUMN last_name text NOT NULL DEFAULT '',
 ADD COLUMN date_joined timestamptz NOT NULL DEFAULT now(),
 ADD COLUMN last_login timestamptz;
ALTER TABLE accounts_sessions ADD COLUMN backend text NOT NULL DEFAULT 'password';
CREATE INDEX accounts_users_username_normalized ON accounts_users (lower(btrim(username)));
CREATE UNIQUE INDEX accounts_users_email_normalized ON accounts_users (lower(btrim(email))) WHERE btrim(email) <> '';
-- +goose Down
DROP INDEX accounts_users_email_normalized;
DROP INDEX accounts_users_username_normalized;
ALTER TABLE accounts_users DROP COLUMN last_login, DROP COLUMN date_joined, DROP COLUMN last_name, DROP COLUMN first_name, DROP COLUMN email;
ALTER TABLE accounts_sessions DROP COLUMN backend;
