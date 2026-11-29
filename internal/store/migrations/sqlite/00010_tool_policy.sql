-- +goose Up
ALTER TABLE turns ADD COLUMN tool_policy TEXT;
ALTER TABLE turns ADD COLUMN tool_policy_version INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE turns DROP COLUMN tool_policy_version;
ALTER TABLE turns DROP COLUMN tool_policy;
