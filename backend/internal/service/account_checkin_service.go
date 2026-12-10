package service

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
)

const checkinMaxAttempts = 3

type AccountCheckinService struct {
	db            *sql.DB
	accounts      AccountRepository
	providers     map[string]AccountCheckinProvider
	notifications *NotificationCenter
	startOnce     sync.Once
	cancel        context.CancelFunc
	done          chan struct{}
	wake          chan struct{}
}
type CheckinProviderInfo struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Timezone string `json:"timezone"`
}
type CheckinAccountOption struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Provider string `json:"provider"`
}
type CheckinTask struct {
	ID           int64   `json:"id"`
	Name         string  `json:"name"`
	AccountIDs   []int64 `json:"account_ids"`
	Provider     string  `json:"provider"`
	Enabled      bool    `json:"enabled"`
	ScheduleTime string  `json:"schedule_time"`
}
type CheckinTaskMember struct {
	CanRun    bool   `json:"can_run"`
	AccountID int64  `json:"account_id"`
	Name      string `json:"name"`
	CheckinOutcome
}
type CheckinTaskView struct {
	CheckinTask
	Members []CheckinTaskMember `json:"members"`
}
type checkinMember struct {
	TaskID    int64
	AccountID int64
	Provider  string
}
type CheckinQueued struct {
	Queued int64  `json:"queued"`
	Reason string `json:"reason,omitempty"`
}
type CheckinPage struct {
	Providers []CheckinProviderInfo  `json:"providers"`
	Accounts  []CheckinAccountOption `json:"accounts"`
	Tasks     []CheckinTaskView      `json:"tasks"`
}
type CheckinRecord struct {
	AccountID int64  `json:"account_id"`
	Provider  string `json:"provider"`
	Name      string `json:"name"`
	Day       string `json:"day"`
	CheckinOutcome
	Attempts  int       `json:"attempts"`
	UpdatedAt time.Time `json:"updated_at"`
}

// CheckinTaskRecord groups recorded outcomes by the original task and provider
// day. The membership snapshot is deliberately independent of the live task.
type CheckinTaskRecord struct {
	TaskID    int64           `json:"task_id"`
	Name      string          `json:"name"`
	Provider  string          `json:"provider"`
	Day       string          `json:"day"`
	UpdatedAt time.Time       `json:"updated_at"`
	Members   []CheckinRecord `json:"members"`
}

// One additional explicitly requested attempt is permitted after a failure
// or reauthorization. Never retry a rate-limited or ineligible account.
const checkinManualRetrySQL = `r.status IN ('failed','auth_required') AND NOT r.manual_retry_used
	AND r.detail <> 'Provider rate limit; no automatic retry today'`

func NewAccountCheckinService(db *sql.DB, accounts AccountRepository, notifications *NotificationCenter, providers ...AccountCheckinProvider) *AccountCheckinService {
	registry := make(map[string]AccountCheckinProvider)
	for _, p := range providers {
		registry[p.ID()] = p
	}
	return &AccountCheckinService{db: db, accounts: accounts, notifications: notifications, providers: registry, done: make(chan struct{}), wake: make(chan struct{}, 1)}
}
func ProvideAccountCheckinService(db *sql.DB, accounts AccountRepository, tokens *CodeBuddyTokenProvider, notifications *NotificationCenter) *AccountCheckinService {
	s := NewAccountCheckinService(db, accounts, notifications, NewWorkBuddyCheckinProvider(tokens))
	s.Start()
	return s
}
func (s *AccountCheckinService) providerIDs() []string {
	ids := make([]string, 0, len(s.providers))
	for id := range s.providers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// Selection honors the account's scheduling switch, not transient gateway cooldowns.
// Already-enrolled members and manual execution use separate rules.
func checkinAccountSelectable(p AccountCheckinProvider, a *Account) bool {
	return a != nil && a.IsActive() && a.Schedulable && p.Supports(a)
}

func (s *AccountCheckinService) List(ctx context.Context) (CheckinPage, error) {
	page := CheckinPage{Providers: []CheckinProviderInfo{}, Accounts: []CheckinAccountOption{}, Tasks: []CheckinTaskView{}}
	for _, id := range s.providerIDs() {
		p := s.providers[id]
		page.Providers = append(page.Providers, CheckinProviderInfo{ID: id, Label: p.Label(), Timezone: p.Location().String()})
		accounts, err := s.accounts.ListByPlatform(ctx, p.Platform())
		if err != nil {
			return page, err
		}
		for i := range accounts {
			a := &accounts[i]
			if checkinAccountSelectable(p, a) {
				page.Accounts = append(page.Accounts, CheckinAccountOption{ID: a.ID, Name: a.Name, Provider: id})
			}
		}
		rows, err := s.db.QueryContext(ctx, "SELECT id,name,provider,enabled,schedule_time FROM account_checkin_task_groups WHERE provider=$1 ORDER BY id", id)
		if err != nil {
			return page, err
		}
		index := make(map[int64]int)
		for rows.Next() {
			var v CheckinTaskView
			if err = rows.Scan(&v.ID, &v.Name, &v.Provider, &v.Enabled, &v.ScheduleTime); err != nil {
				_ = rows.Close()
				return page, err
			}
			v.AccountIDs = []int64{}
			v.Members = []CheckinTaskMember{}
			index[v.ID] = len(page.Tasks)
			page.Tasks = append(page.Tasks, v)
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return page, err
		}
		rows, err = s.db.QueryContext(ctx, `SELECT g.id,m.account_id,a.name,
			`+checkinMemberStatusSQL+`,COALESCE(r.credit,0),COALESCE(r.detail,''),
			COALESCE(a.deleted_at IS NULL AND a.platform=$4 AND a.parent_account_id IS NULL AND a.type=$6
			AND ((m.manual_requested_day IS DISTINCT FROM $2::date AND (r.account_id IS NULL OR r.status='retry'))
			OR (`+checkinManualRetrySQL+` AND r.attempts<=$5)),FALSE)
			FROM account_checkin_task_members m JOIN account_checkin_task_groups g ON g.id=m.task_id
			JOIN accounts a ON a.id=m.account_id LEFT JOIN account_checkin_results r
			ON r.account_id=m.account_id AND r.provider=g.provider AND r.checkin_day=$2::date
			WHERE g.provider=$1 ORDER BY g.id,m.account_id`, id, time.Now().In(p.Location()).Format("2006-01-02"), StatusActive, p.Platform(), checkinMaxAttempts, AccountTypeOAuth)
		if err != nil {
			return page, err
		}
		for rows.Next() {
			var groupID int64
			var member CheckinTaskMember
			if err = rows.Scan(&groupID, &member.AccountID, &member.Name, &member.Status, &member.Credit, &member.Detail, &member.CanRun); err != nil {
				_ = rows.Close()
				return page, err
			}
			if member.Status == checkinSkipped && member.Detail == "" {
				member.Detail = "Account unavailable for check-in"
			}
			if i, ok := index[groupID]; ok {
				page.Tasks[i].Members = append(page.Tasks[i].Members, member)
				page.Tasks[i].AccountIDs = append(page.Tasks[i].AccountIDs, member.AccountID)
			}
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return page, err
		}
	}
	return page, nil
}

func validateCheckinTask(t CheckinTask) error {
	if t.ID < 0 || len(t.AccountIDs) == 0 {
		return errors.New("select at least one account")
	}
	if len([]rune(strings.TrimSpace(t.Name))) > 100 {
		return errors.New("task name is too long")
	}
	if parsed, err := time.Parse("15:04", t.ScheduleTime); err != nil || parsed.Format("15:04") != t.ScheduleTime {
		return errors.New("invalid schedule time; use HH:mm")
	}
	seen := make(map[int64]bool, len(t.AccountIDs))
	for _, id := range t.AccountIDs {
		if id <= 0 || seen[id] {
			return errors.New("invalid or duplicate account")
		}
		seen[id] = true
	}
	return nil
}

func (s *AccountCheckinService) Save(ctx context.Context, t CheckinTask) (CheckinTask, error) {
	p := s.providers[t.Provider]
	if p == nil {
		return t, errors.New("unsupported check-in provider")
	}
	if err := validateCheckinTask(t); err != nil {
		return t, err
	}
	t.Name = strings.TrimSpace(t.Name)
	if t.Name == "" {
		t.Name = p.Label()
	}
	// Resolve accounts before acquiring a transaction connection. This also
	// avoids exhausting a small database connection pool during account lookup.
	eligible := make(map[int64]bool, len(t.AccountIDs))
	for _, id := range t.AccountIDs {
		a, err := s.accounts.GetByID(ctx, id)
		eligible[id] = err == nil && checkinAccountSelectable(p, a)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return t, err
	}
	defer func() { _ = tx.Rollback() }()
	existing := make(map[int64]bool)
	if t.ID == 0 {
		err = tx.QueryRowContext(ctx, "INSERT INTO account_checkin_task_groups(name,provider,enabled,schedule_time) VALUES($1,$2,$3,$4) RETURNING id", t.Name, t.Provider, t.Enabled, t.ScheduleTime).Scan(&t.ID)
		if err != nil {
			return t, err
		}
	} else {
		var provider string
		if err = tx.QueryRowContext(ctx, "SELECT provider FROM account_checkin_task_groups WHERE id=$1 FOR UPDATE", t.ID).Scan(&provider); err != nil {
			return t, err
		}
		if provider != t.Provider {
			return t, errors.New("cannot change the task provider")
		}
		rows, err := tx.QueryContext(ctx, "SELECT account_id FROM account_checkin_task_members WHERE task_id=$1", t.ID)
		if err != nil {
			return t, err
		}
		for rows.Next() {
			var id int64
			if err = rows.Scan(&id); err != nil {
				_ = rows.Close()
				return t, err
			}
			existing[id] = true
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return t, err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE account_checkin_task_groups SET name=$2,enabled=$3,schedule_time=$4,updated_at=NOW() WHERE id=$1", t.ID, t.Name, t.Enabled, t.ScheduleTime); err != nil {
			return t, err
		}
	}
	// Retain members already in this task, including temporarily unavailable accounts.
	// Membership has a unique account_id, so another task cannot claim it concurrently.
	for _, id := range t.AccountIDs {
		if existing[id] {
			delete(existing, id)
			continue
		}
		if !eligible[id] {
			return t, errors.New("account does not support this check-in provider")
		}
		result, err := tx.ExecContext(ctx, "INSERT INTO account_checkin_task_members(account_id,task_id) VALUES($1,$2) ON CONFLICT(account_id) DO NOTHING", id, t.ID)
		if err != nil {
			return t, err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return t, err
		}
		if n != 1 {
			return t, errors.New("account already belongs to another check-in task")
		}
	}
	for id := range existing {
		if _, err = tx.ExecContext(ctx, "DELETE FROM account_checkin_task_members WHERE task_id=$1 AND account_id=$2", t.ID, id); err != nil {
			return t, err
		}
	}
	if err = tx.Commit(); err != nil {
		return t, err
	}
	return t, nil
}
func (s *AccountCheckinService) Delete(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM account_checkin_task_groups WHERE id=$1", id)
	return err
}
func (s *AccountCheckinService) History(ctx context.Context) ([]CheckinTaskRecord, error) {
	// Limit by complete task-day groups rather than individual account rows.
	rows, err := s.db.QueryContext(ctx, `WITH recent AS (
		SELECT COALESCE(task_id,0) AS task_id,provider,checkin_day,MAX(updated_at) AS latest
		FROM account_checkin_results GROUP BY COALESCE(task_id,0),provider,checkin_day
		ORDER BY latest DESC,task_id,provider,checkin_day DESC LIMIT 100
	)
	SELECT q.task_id,r.task_name,r.account_id,r.provider,r.account_name,r.checkin_day::text,
		r.status,r.credit,r.detail,r.attempts,r.updated_at
	FROM recent q JOIN account_checkin_results r ON COALESCE(r.task_id,0)=q.task_id
		AND r.provider=q.provider AND r.checkin_day=q.checkin_day
	ORDER BY q.latest DESC,q.task_id,q.provider,q.checkin_day DESC,r.updated_at DESC,r.account_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	records := make([]CheckinTaskRecord, 0)
	type groupKey struct {
		id            int64
		provider, day string
	}
	index := make(map[groupKey]int)
	for rows.Next() {
		var v CheckinRecord
		var taskID int64
		var taskName string
		if err = rows.Scan(&taskID, &taskName, &v.AccountID, &v.Provider, &v.Name, &v.Day, &v.Status, &v.Credit, &v.Detail, &v.Attempts, &v.UpdatedAt); err != nil {
			return nil, err
		}
		key := groupKey{taskID, v.Provider, v.Day}
		i, ok := index[key]
		if !ok {
			i = len(records)
			index[key] = i
			records = append(records, CheckinTaskRecord{TaskID: taskID, Name: taskName, Provider: v.Provider, Day: v.Day, UpdatedAt: v.UpdatedAt, Members: []CheckinRecord{}})
		}
		records[i].Members = append(records[i].Members, v)
	}
	return records, rows.Err()
}

// RunManual durably queues the selected task's members for today. The
// scheduler consumes the same queue and daily claims even on another replica.
func (s *AccountCheckinService) RunManual(ctx context.Context, id int64) (CheckinQueued, error) {
	var provider string
	if err := s.db.QueryRowContext(ctx, "SELECT provider FROM account_checkin_task_groups WHERE id=$1", id).Scan(&provider); err != nil {
		return CheckinQueued{}, err
	}
	p := s.providers[provider]
	if p == nil {
		return CheckinQueued{}, errors.New("unsupported check-in provider")
	}
	day := time.Now().In(p.Location()).Format("2006-01-02")
	// Reserve the extra attempt and queue it atomically. Keep the existing
	// next_attempt_at backoff; clicking again cannot bypass the cooldown.
	var n int64
	err := s.db.QueryRowContext(ctx, `WITH eligible AS (
		SELECT m.account_id FROM account_checkin_task_members m
		JOIN account_checkin_task_groups g ON g.id=m.task_id
		JOIN accounts a ON a.id=m.account_id
		WHERE g.id=$1 AND g.provider=$3 AND a.deleted_at IS NULL
		AND a.platform=$4 AND a.parent_account_id IS NULL AND a.type=$5
	), retried AS (
		UPDATE account_checkin_results r SET status='retry',manual_retry_used=TRUE,updated_at=NOW()
		FROM eligible e WHERE r.account_id=e.account_id AND r.provider=$3 AND r.checkin_day=$2::date
		AND `+checkinManualRetrySQL+` AND r.attempts<=$6
		RETURNING r.account_id
	), queued AS (
		UPDATE account_checkin_task_members m SET manual_requested_day=$2::date
		FROM eligible e WHERE m.task_id=$1 AND m.account_id=e.account_id
		AND (EXISTS(SELECT 1 FROM retried x WHERE x.account_id=m.account_id)
		OR (m.manual_requested_day IS DISTINCT FROM $2::date AND NOT EXISTS(
			SELECT 1 FROM account_checkin_results r WHERE r.account_id=m.account_id
			AND r.provider=$3 AND r.checkin_day=$2::date AND r.status<>'retry')))
		RETURNING m.account_id
	)
	SELECT COUNT(*) FROM queued`, id, day, provider, p.Platform(), AccountTypeOAuth, checkinMaxAttempts).Scan(&n)
	if err != nil {
		return CheckinQueued{}, err
	}
	if n == 0 {
		// Read after the queue statement so a concurrent winning click is visible.
		var reason string
		err = s.db.QueryRowContext(ctx, `SELECT COALESCE(string_agg(DISTINCT reason, '; ' ORDER BY reason), 'No task members') FROM (
			SELECT CASE
			WHEN a.deleted_at IS NOT NULL OR a.platform<>$4 OR a.parent_account_id IS NOT NULL OR a.type<>$5 THEN 'Account unavailable for check-in'
			WHEN r.status='running' THEN 'Check-in is running'
			WHEN r.status='retry' THEN 'Retry already scheduled'
			WHEN r.status IS NOT NULL THEN concat_ws(': ',r.status,NULLIF(r.detail,''))
			WHEN m.manual_requested_day=$2::date THEN 'Check-in already queued'
			ELSE 'Task membership changed' END AS reason
			FROM account_checkin_task_members m JOIN accounts a ON a.id=m.account_id
			LEFT JOIN account_checkin_results r ON r.account_id=m.account_id AND r.provider=$3 AND r.checkin_day=$2::date
			WHERE m.task_id=$1) reasons`, id, day, provider, p.Platform(), AccountTypeOAuth).Scan(&reason)
		return CheckinQueued{Reason: reason}, err
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return CheckinQueued{Queued: n}, nil
}
func (s *AccountCheckinService) run(ctx context.Context, t checkinMember, day, clock string) error {
	p := s.providers[t.Provider]
	if p == nil {
		return errors.New("unsupported check-in provider")
	}
	var attempts int
	var manualRetry, manual bool
	err := s.db.QueryRowContext(ctx, `INSERT INTO account_checkin_results(account_id,provider,checkin_day,account_name,status,next_attempt_at,task_id,task_name)
		SELECT a.id,g.provider,$3::date,a.name,'running',NOW()+INTERVAL '2 minutes',g.id,g.name
		FROM account_checkin_task_members m JOIN account_checkin_task_groups g ON g.id=m.task_id JOIN accounts a ON a.id=m.account_id
		WHERE m.task_id=$1 AND m.account_id=$2 AND g.provider=$4 AND a.deleted_at IS NULL
		AND a.platform=$8 AND a.parent_account_id IS NULL AND a.type=$9
		AND (m.manual_requested_day=$3::date OR (g.enabled AND g.schedule_time<=$5 AND a.status=$7))
		ON CONFLICT(account_id,provider,checkin_day) DO UPDATE SET status='running',attempts=account_checkin_results.attempts+1,next_attempt_at=NOW()+INTERVAL '2 minutes',updated_at=NOW()
		WHERE (account_checkin_results.status='retry' OR (account_checkin_results.status='running' AND NOT account_checkin_results.manual_retry_used)) AND account_checkin_results.next_attempt_at<=NOW()
		AND account_checkin_results.attempts<$6+CASE WHEN account_checkin_results.manual_retry_used THEN 1 ELSE 0 END RETURNING attempts,manual_retry_used,EXISTS(SELECT 1 FROM account_checkin_task_members WHERE task_id=$1 AND account_id=$2 AND manual_requested_day=$3::date)`, t.TaskID, t.AccountID, day, t.Provider, clock, checkinMaxAttempts, StatusActive, p.Platform(), AccountTypeOAuth).Scan(&attempts, &manualRetry, &manual)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	runCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	a, lookupErr := s.accounts.GetByID(runCtx, t.AccountID)
	var out CheckinOutcome
	if lookupErr != nil {
		out = CheckinOutcome{Status: CheckinRetry, Detail: "Unable to load account"}
	} else if !p.Supports(a) {
		out = CheckinOutcome{Status: CheckinNotEligible, Detail: "Account is no longer eligible"}
	} else if !manual && !a.IsActive() {
		// Do not record a local state change as a terminal provider refusal.
		out = CheckinOutcome{Status: CheckinFailed, Detail: "Automatic check-in skipped: account disabled"}
	} else {
		if manual && p.ID() == "workbuddy" {
			runCtx = context.WithValue(runCtx, manualWorkBuddyCheckinKey{}, t.AccountID)
		}
		out = p.Checkin(runCtx, a)
	}
	cancel()
	if out.Status == CheckinRetry && (attempts >= checkinMaxAttempts || manualRetry) {
		out.Status = CheckinFailed
	}
	// Persist even if the browser disconnects after the provider has replied.
	saveCtx, saveCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer saveCancel()
	result, err := s.db.ExecContext(saveCtx, "UPDATE account_checkin_results SET status=$5,credit=$6,detail=$7,updated_at=NOW(),next_attempt_at=NOW()+INTERVAL '15 minutes' WHERE account_id=$1 AND provider=$2 AND checkin_day=$3::date AND attempts=$4 AND status='running'", t.AccountID, p.ID(), day, attempts, out.Status, out.Credit, out.Detail)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("check-in attempt no longer owns its lease")
	}
	return nil
}
func (s *AccountCheckinService) Start() {
	s.startOnce.Do(func() {
		ctx, cancel := context.WithCancel(context.Background())
		s.cancel = cancel
		go func() {
			defer close(s.done)
			ticker := time.NewTicker(time.Minute)
			defer ticker.Stop()
			for {
				s.runDue(ctx)
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				case <-s.wake:
				}
			}
		}()
	})
}
func (s *AccountCheckinService) Stop() {
	if s.cancel != nil {
		s.cancel()
		<-s.done
	}
}
func (s *AccountCheckinService) runDue(ctx context.Context) {
	for _, id := range s.providerIDs() {
		if ctx.Err() != nil {
			return
		}
		p := s.providers[id]
		now := time.Now().In(p.Location())
		day := now.Format("2006-01-02")
		// Release exhausted crash leases instead of leaving "running" forever.
		if _, err := s.db.ExecContext(ctx, "UPDATE account_checkin_results SET status='failed',detail='Attempt interrupted; outcome unknown',updated_at=NOW() WHERE provider=$1 AND status='running' AND (attempts>=$2 OR manual_retry_used) AND next_attempt_at<=NOW()", id, checkinMaxAttempts); err != nil {
			slog.Warn("account check-in lease cleanup failed")
			continue
		}
		rows, err := s.db.QueryContext(ctx, `SELECT g.id,m.account_id,g.provider FROM account_checkin_task_members m JOIN account_checkin_task_groups g ON g.id=m.task_id
			JOIN accounts a ON a.id=m.account_id LEFT JOIN account_checkin_results r ON r.account_id=m.account_id AND r.provider=g.provider AND r.checkin_day=$2::date
			WHERE g.provider=$1 AND a.deleted_at IS NULL
			AND a.platform=$6 AND a.parent_account_id IS NULL AND a.type=$7
			AND (m.manual_requested_day=$2::date OR (g.enabled AND g.schedule_time<=$3 AND a.status=$5))
			AND (r.account_id IS NULL OR ((r.status='retry' OR (r.status='running' AND NOT r.manual_retry_used)) AND r.attempts<$4+CASE WHEN r.manual_retry_used THEN 1 ELSE 0 END AND r.next_attempt_at<=NOW()))
			ORDER BY (m.manual_requested_day=$2::date) DESC NULLS LAST,g.id,m.account_id LIMIT 10`, id, day, now.Format("15:04"), checkinMaxAttempts, StatusActive, p.Platform(), AccountTypeOAuth)

		if err != nil {
			slog.Warn("account check-in due query failed")
			continue
		}
		tasks := make([]checkinMember, 0)
		for rows.Next() {
			var t checkinMember
			if err = rows.Scan(&t.TaskID, &t.AccountID, &t.Provider); err != nil {
				break
			}
			tasks = append(tasks, t)
		}
		if err == nil {
			err = rows.Err()
		}
		_ = rows.Close()
		if err != nil {
			slog.Warn("account check-in task scan failed")
			continue
		}
		for _, t := range tasks {
			if ctx.Err() != nil {
				return
			}
			current := time.Now().In(p.Location())
			if current.Format("2006-01-02") != day {
				break
			}
			if err = s.run(ctx, t, day, current.Format("15:04")); err != nil && ctx.Err() == nil {
				slog.Warn("account check-in execution failed", "account_id", t.AccountID)
			}
			// Low-frequency, serial processing, including between accounts.
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
		if ctx.Err() == nil && s.notifications != nil {
			if err := s.publishCheckinSummaries(ctx, p, day, now.Format("15:04")); err != nil {
				slog.Warn("check-in summary finalization failed", "provider", id)
			}
		}
	}
}
