-- A task generates at most one completed summary per provider day, regardless
-- of notification settings, restarts or the number of scheduler replicas.
CREATE TABLE account_checkin_group_summaries (
    task_id BIGINT NOT NULL REFERENCES account_checkin_task_groups(id) ON DELETE CASCADE,
    checkin_day DATE NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (task_id, checkin_day)
);

-- Do not replay completed WorkBuddy tasks on the upgrade day. Individual
-- delivery records from earlier versions and all account results are retained.
INSERT INTO account_checkin_group_summaries(task_id, checkin_day)
SELECT g.id, (NOW() AT TIME ZONE 'Asia/Shanghai')::date
FROM account_checkin_task_groups g
WHERE g.provider = 'workbuddy'
AND EXISTS (
    SELECT 1 FROM account_checkin_task_members m
    JOIN account_checkin_results r ON r.account_id=m.account_id AND r.provider=g.provider
    WHERE m.task_id=g.id AND r.checkin_day=(NOW() AT TIME ZONE 'Asia/Shanghai')::date
    AND r.status IN ('success','already','failed','auth_required','not_eligible','event_ended')
)
AND NOT EXISTS (
    SELECT 1 FROM account_checkin_task_members m JOIN accounts a ON a.id=m.account_id
    LEFT JOIN account_checkin_results r ON r.account_id=m.account_id AND r.provider=g.provider
        AND r.checkin_day=(NOW() AT TIME ZONE 'Asia/Shanghai')::date
    WHERE m.task_id=g.id AND (
        r.status IN ('running','retry')
        OR (r.account_id IS NULL AND a.deleted_at IS NULL AND a.status='active'
            AND a.platform='codebuddy' AND a.parent_account_id IS NULL)
    )
)
ON CONFLICT DO NOTHING;
