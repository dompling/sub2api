package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

const checkinSkipped = "skipped"

// Shared by the list and summary queries. A completed result is authoritative
// even if its account was later disabled. In-flight/manual work is not treated
// as complete simply because an account is currently unavailable.
// Arguments: $2 provider day, $3 active status, $4 platform.
const checkinMemberStatusSQL = `CASE
	WHEN r.status IN ('success','already','failed','auth_required','not_eligible','event_ended') THEN r.status
	WHEN r.status='running' AND r.next_attempt_at>NOW() THEN r.status
	WHEN a.deleted_at IS NOT NULL OR a.platform IS DISTINCT FROM $4 OR a.parent_account_id IS NOT NULL OR a.type IS DISTINCT FROM 'oauth' THEN 'skipped'
	WHEN m.manual_requested_day=$2::date THEN COALESCE(r.status,'queued')
	WHEN a.status IS DISTINCT FROM $3 THEN 'skipped'
	ELSE COALESCE(r.status,'pending') END`

type checkinSummaryMember struct {
	Name   string
	Status string
	Credit float64
	Detail string
}

func checkinSummaryLine(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > limit {
		return string(r[:limit-1]) + "…"
	}
	return s
}

func checkinSummaryStatus(status string) string {
	switch status {
	case CheckinSuccess:
		return "签到成功"
	case CheckinAlready:
		return "今日已签"
	case CheckinFailed:
		return "签到失败"
	case CheckinAuthRequired:
		return "需要重新授权"
	case CheckinNotEligible:
		return "不符合资格"
	case CheckinEnded:
		return "活动结束"
	case checkinSkipped:
		return "账号不可用"
	default:
		return status
	}
}

// A nil/nonterminal membership snapshot must never generate a premature
// message. Put failures first, and bound the message below Telegram's limit.
func buildCheckinSummary(taskID int64, name, provider, label, day string, members []checkinSummaryMember) (NotificationEvent, bool) {
	if len(members) == 0 {
		return NotificationEvent{}, false
	}
	success, already, failed, skipped := 0, 0, 0, 0
	var credit float64
	issues := make([]string, 0)
	okLines := make([]string, 0)
	for _, m := range members {
		line := checkinSummaryLine(m.Name, 80) + " · " + checkinSummaryStatus(m.Status)
		switch m.Status {
		case CheckinSuccess:
			success++
			credit += m.Credit
			line += fmt.Sprintf(" (+%g)", m.Credit)
			okLines = append(okLines, line)
		case CheckinAlready:
			already++
			okLines = append(okLines, line)
		case checkinSkipped, CheckinFailed, CheckinAuthRequired, CheckinNotEligible, CheckinEnded:
			if m.Status == checkinSkipped {
				skipped++
			} else {
				failed++
			}
			if detail := checkinSummaryLine(m.Detail, 120); detail != "" {
				line += " · " + detail
			}
			issues = append(issues, line)
		default:
			return NotificationEvent{}, false
		}
	}
	message := fmt.Sprintf("%s\n%s · %s\n\n账号：%d 个\n成功：%d  |  已签：%d\n失败：%d  |  跳过：%d\n本日获得积分：%g",
		checkinSummaryLine(name, 100), checkinSummaryLine(label, 100), day, len(members), success, already, failed, skipped, credit)
	lines := append(issues, okLines...)
	// Reserve room for title and omitted-account count.
	for i, line := range lines {
		if len([]rune(message))+len([]rune(line))+4 > 3500 {
			message += fmt.Sprintf("\n… 另有 %d 个账号，详情见签到记录", len(lines)-i)
			break
		}
		if i == 0 {
			message += "\n\n账号明细"
		}
		message += "\n• " + line
	}
	return NotificationEvent{
		Key:  fmt.Sprintf("checkin:group:%s:%d:%s", provider, taskID, day),
		Type: NotificationCheckinSummary, Title: "账号签到汇总",
		Message: message, CheckinSuccess: success+already > 0, CheckinFailure: failed+skipped > 0,
	}, true
}

func (s *AccountCheckinService) publishCheckinSummaries(ctx context.Context, p AccountCheckinProvider, day, clock string) error {
	rows, err := s.db.QueryContext(ctx, `SELECT g.id FROM account_checkin_task_groups g
		WHERE g.provider=$1
		AND NOT EXISTS(SELECT 1 FROM account_checkin_group_summaries q WHERE q.task_id=g.id AND q.checkin_day=$2::date)
		AND ((g.enabled AND g.schedule_time<=$3) OR EXISTS (
			SELECT 1 FROM account_checkin_task_members m LEFT JOIN account_checkin_results r
			ON r.account_id=m.account_id AND r.provider=g.provider AND r.checkin_day=$2::date
			WHERE m.task_id=g.id AND (m.manual_requested_day=$2::date OR r.account_id IS NOT NULL)))
		ORDER BY g.id`, p.ID(), day, clock)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return err
	}
	var combined error
	for _, id := range ids {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err = s.finalizeCheckinSummary(ctx, p, id, day); err != nil {
			combined = errors.Join(combined, err)
		}
	}
	return combined
}

func (s *AccountCheckinService) finalizeCheckinSummary(ctx context.Context, p AccountCheckinProvider, id int64, day string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var name string
	// Save also locks the task row: membership changes cannot race the snapshot.
	err = tx.QueryRowContext(ctx, "SELECT name FROM account_checkin_task_groups WHERE id=$1 AND provider=$2 FOR UPDATE", id, p.ID()).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT a.name,`+checkinMemberStatusSQL+`,COALESCE(r.credit,0),COALESCE(r.detail,'')
		FROM account_checkin_task_members m JOIN account_checkin_task_groups g ON g.id=m.task_id
		JOIN accounts a ON a.id=m.account_id LEFT JOIN account_checkin_results r
		ON r.account_id=m.account_id AND r.provider=g.provider AND r.checkin_day=$2::date
		WHERE g.id=$1 ORDER BY m.account_id`, id, day, StatusActive, p.Platform())
	if err != nil {
		return err
	}
	var members []checkinSummaryMember
	for rows.Next() {
		var m checkinSummaryMember
		if err = rows.Scan(&m.Name, &m.Status, &m.Credit, &m.Detail); err != nil {
			_ = rows.Close()
			return err
		}
		members = append(members, m)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return err
	}
	event, ready := buildCheckinSummary(id, name, p.ID(), p.Label(), day, members)
	if !ready {
		return nil
	}
	result, err := tx.ExecContext(ctx, "INSERT INTO account_checkin_group_summaries(task_id,checkin_day) VALUES($1,$2::date) ON CONFLICT DO NOTHING", id, day)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return tx.Commit()
	}
	// Consume the task-day marker even when notifications are switched off.
	// The marker and outbox entry commit atomically; retries cannot duplicate it.
	if err = s.notifications.enqueue(ctx, tx, event); err != nil {
		return err
	}
	return tx.Commit()
}
