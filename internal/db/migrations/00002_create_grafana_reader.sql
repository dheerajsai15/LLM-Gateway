-- +goose Up
-- The role has no password here, so it cannot log in until an admin sets one
-- with \password. A password in this file would go into Git.
CREATE ROLE grafana_reader LOGIN;
GRANT SELECT ON usage_logs TO grafana_reader;
GRANT SELECT (id, name) ON api_keys TO grafana_reader;

-- +goose Down
-- Postgres refuses to drop a role that still has privileges.
REVOKE ALL ON usage_logs, api_keys FROM grafana_reader;
DROP ROLE grafana_reader;
