-- Keep one task per previously configured account on upgrade.
-- Check-in results and notification history remain account-scoped.
CREATE TABLE account_checkin_task_groups (
    id BIGSERIAL PRIMARY KEY,
    name TEXT NOT NULL,
    provider TEXT NOT NULL,
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    schedule_time VARCHAR(5) NOT NULL DEFAULT '08:00',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
INSERT INTO account_checkin_task_groups (id, name, provider, enabled, schedule_time, updated_at)
SELECT t.account_id, a.name, t.provider, t.enabled, t.schedule_time, t.updated_at
FROM account_checkin_tasks t JOIN accounts a ON a.id = t.account_id;
SELECT setval(
    pg_get_serial_sequence('account_checkin_task_groups', 'id'),
    COALESCE(MAX(id), 1),
    COUNT(*) > 0
) FROM account_checkin_task_groups;

ALTER TABLE account_checkin_tasks RENAME TO account_checkin_task_members;
ALTER TABLE account_checkin_task_members ADD COLUMN task_id BIGINT;
UPDATE account_checkin_task_members SET task_id = account_id;
ALTER TABLE account_checkin_task_members
    ALTER COLUMN task_id SET NOT NULL,
    ADD CONSTRAINT account_checkin_members_task_fk FOREIGN KEY (task_id)
        REFERENCES account_checkin_task_groups(id) ON DELETE CASCADE,
    ADD COLUMN manual_requested_day DATE,
    DROP COLUMN provider,
    DROP COLUMN enabled,
    DROP COLUMN schedule_time,
    DROP COLUMN updated_at;
CREATE INDEX idx_account_checkin_members_task ON account_checkin_task_members(task_id);
