-- Keep the task identity and name with each daily account result. No task
-- foreign key: deleting a task must not delete or rename historical records.
ALTER TABLE account_checkin_results
    ADD COLUMN task_id BIGINT,
    ADD COLUMN task_name TEXT NOT NULL DEFAULT '',
    ADD COLUMN manual_retry_used BOOLEAN NOT NULL DEFAULT FALSE;

-- Earlier releases did not store task identity. Reconstruct using the
-- membership available at upgrade time; unmatched records remain legacy.
UPDATE account_checkin_results r
SET task_id=g.id, task_name=g.name
FROM account_checkin_task_members m
JOIN account_checkin_task_groups g ON g.id=m.task_id
WHERE r.account_id=m.account_id AND r.provider=g.provider;

CREATE INDEX idx_account_checkin_results_task_day
ON account_checkin_results(provider, task_id, checkin_day);
