package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sort"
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
	AccountID    int64  `json:"account_id"`
	Provider     string `json:"provider"`
	Enabled      bool   `json:"enabled"`
	ScheduleTime string `json:"schedule_time"`
}
type CheckinTaskView struct {
	CheckinTask
	Name   string  `json:"name"`
	Status string  `json:"status"`
	Credit float64 `json:"credit"`
	Detail string  `json:"detail"`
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

func NewAccountCheckinService(db *sql.DB, accounts AccountRepository, notifications *NotificationCenter, providers ...AccountCheckinProvider) *AccountCheckinService {
	registry := make(map[string]AccountCheckinProvider)
	for _, p := range providers {
		registry[p.ID()] = p
	}
	return &AccountCheckinService{db: db, accounts: accounts, notifications: notifications, providers: registry, done: make(chan struct{})}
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
			if p.Supports(a) {
				page.Accounts = append(page.Accounts, CheckinAccountOption{ID: a.ID, Name: a.Name, Provider: id})
			}
		}
		rows, err := s.db.QueryContext(ctx, "SELECT t.account_id,t.provider,t.enabled,t.schedule_time,a.name,COALESCE(r.status,'pending'),COALESCE(r.credit,0),COALESCE(r.detail,'') FROM account_checkin_tasks t JOIN accounts a ON a.id=t.account_id LEFT JOIN account_checkin_results r ON r.account_id=t.account_id AND r.provider=t.provider AND r.checkin_day=$2::date WHERE t.provider=$1 AND a.deleted_at IS NULL ORDER BY t.account_id", id, time.Now().In(p.Location()).Format("2006-01-02"))
		if err != nil {
			return page, err
		}
		for rows.Next() {
			var v CheckinTaskView
			if err = rows.Scan(&v.AccountID, &v.Provider, &v.Enabled, &v.ScheduleTime, &v.Name, &v.Status, &v.Credit, &v.Detail); err != nil {
				_ = rows.Close()
				return page, err
			}
			page.Tasks = append(page.Tasks, v)
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return page, err
		}
	}
	return page, nil
}
func (s *AccountCheckinService) Save(ctx context.Context, t CheckinTask) error {
	p := s.providers[t.Provider]
	if p == nil {
		return errors.New("Unsupported check-in provider")
	}
	if parsed, err := time.Parse("15:04", t.ScheduleTime); err != nil || parsed.Format("15:04") != t.ScheduleTime {
		return errors.New("Invalid schedule time; use HH:mm")
	}
	a, err := s.accounts.GetByID(ctx, t.AccountID)
	if err != nil {
		return errors.New("Account not found")
	}
	if !p.Supports(a) {
		return errors.New("Account does not support this check-in provider")
	}
	_, err = s.db.ExecContext(ctx, "INSERT INTO account_checkin_tasks(account_id,provider,enabled,schedule_time) VALUES ($1,$2,$3,$4) ON CONFLICT (account_id) DO UPDATE SET provider=EXCLUDED.provider,enabled=EXCLUDED.enabled,schedule_time=EXCLUDED.schedule_time,updated_at=NOW()", t.AccountID, t.Provider, t.Enabled, t.ScheduleTime)
	return err
}
func (s *AccountCheckinService) Delete(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM account_checkin_tasks WHERE account_id=$1", id)
	return err
}
func (s *AccountCheckinService) History(ctx context.Context) ([]CheckinRecord, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT account_id,provider,account_name,checkin_day::text,status,credit,detail,attempts,updated_at FROM account_checkin_results ORDER BY updated_at DESC LIMIT 100")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	records := make([]CheckinRecord, 0)
	for rows.Next() {
		var v CheckinRecord
		if err = rows.Scan(&v.AccountID, &v.Provider, &v.Name, &v.Day, &v.Status, &v.Credit, &v.Detail, &v.Attempts, &v.UpdatedAt); err != nil {
			return nil, err
		}
		records = append(records, v)
	}
	return records, rows.Err()
}
func (s *AccountCheckinService) RunManual(ctx context.Context, id int64) (CheckinOutcome, error) {
	var t CheckinTask
	err := s.db.QueryRowContext(ctx, "SELECT account_id,provider,enabled,schedule_time FROM account_checkin_tasks WHERE account_id=$1", id).Scan(&t.AccountID, &t.Provider, &t.Enabled, &t.ScheduleTime)
	if err != nil {
		return CheckinOutcome{}, errors.New("Check-in task not found")
	}
	return s.run(ctx, t, true)
}
func (s *AccountCheckinService) run(ctx context.Context, t CheckinTask, manual bool) (CheckinOutcome, error) {
	p := s.providers[t.Provider]
	if p == nil {
		return CheckinOutcome{}, errors.New("Unsupported check-in provider")
	}
	a, err := s.accounts.GetByID(ctx, t.AccountID)
	if err != nil || !p.Supports(a) {
		return CheckinOutcome{}, errors.New("Account is no longer eligible")
	}
	day := time.Now().In(p.Location()).Format("2006-01-02")
	// Atomically claim today's attempt. The lease exceeds the network timeout.
	// Manual and scheduled execution use the same claim and cannot double-run.
	var attempts int
	err = s.db.QueryRowContext(ctx, "INSERT INTO account_checkin_results(account_id,provider,checkin_day,account_name,status,next_attempt_at) SELECT $1,$2,$3::date,$4,'running',NOW()+INTERVAL '2 minutes' FROM account_checkin_tasks WHERE account_id=$1 AND provider=$2 AND (enabled OR $5) ON CONFLICT(account_id,provider,checkin_day) DO UPDATE SET status='running',attempts=account_checkin_results.attempts+1,next_attempt_at=NOW()+INTERVAL '2 minutes',updated_at=NOW() WHERE account_checkin_results.status IN ('retry','running') AND account_checkin_results.next_attempt_at<=NOW() AND account_checkin_results.attempts<$6 RETURNING attempts", a.ID, p.ID(), day, a.Name, manual, checkinMaxAttempts).Scan(&attempts)
	if errors.Is(err, sql.ErrNoRows) {
		var out CheckinOutcome
		err = s.db.QueryRowContext(ctx, "SELECT status,credit,detail FROM account_checkin_results WHERE account_id=$1 AND provider=$2 AND checkin_day=$3::date", a.ID, p.ID(), day).Scan(&out.Status, &out.Credit, &out.Detail)
		if errors.Is(err, sql.ErrNoRows) {
			return CheckinOutcome{}, errors.New("Check-in task disabled or removed")
		}
		return out, err
	}
	if err != nil {
		return CheckinOutcome{}, err
	}
	runCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	out := p.Checkin(runCtx, a)
	cancel()
	if out.Status == CheckinRetry && attempts >= checkinMaxAttempts {
		out.Status = CheckinFailed
	}
	// Persist even if the browser disconnects after the provider has replied.
	saveCtx, saveCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer saveCancel()
	tx, err := s.db.BeginTx(saveCtx, nil)
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback() }()
	result, err := tx.ExecContext(saveCtx, "UPDATE account_checkin_results SET status=$5,credit=$6,detail=$7,updated_at=NOW(),next_attempt_at=NOW()+INTERVAL '15 minutes' WHERE account_id=$1 AND provider=$2 AND checkin_day=$3::date AND attempts=$4 AND status='running'", a.ID, p.ID(), day, attempts, out.Status, out.Credit, out.Detail)
	if err != nil {
		return out, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return out, err
	}
	if n != 1 {
		return out, errors.New("Check-in attempt no longer owns its lease")
	}
	eventType := ""
	switch out.Status {
	case CheckinSuccess:
		eventType = NotificationCheckinSuccess
	case CheckinFailed, CheckinAuthRequired, CheckinNotEligible:
		eventType = NotificationCheckinFailure
	}
	if s.notifications != nil && eventType != "" {
		message := fmt.Sprintf("%s · %s\n%s\n%s", p.Label(), day, a.Name, out.Detail)
		if out.Status == CheckinSuccess {
			message += fmt.Sprintf(" (+%g)", out.Credit)
		}
		err = s.notifications.enqueue(saveCtx, tx, NotificationEvent{Key: fmt.Sprintf("checkin:%s:%d:%s", p.ID(), a.ID, day), Type: eventType, Title: "Account check-in", Message: message})
		if err != nil {
			return out, err
		}
	}
	return out, tx.Commit()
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
		if _, err := s.db.ExecContext(ctx, "UPDATE account_checkin_results SET status='failed',detail='Attempt interrupted; outcome unknown',updated_at=NOW() WHERE provider=$1 AND status='running' AND attempts>=$2 AND next_attempt_at<=NOW()", id, checkinMaxAttempts); err != nil {
			slog.Warn("account check-in lease cleanup failed")
			continue
		}
		rows, err := s.db.QueryContext(ctx, "SELECT t.account_id,t.provider,t.enabled,t.schedule_time FROM account_checkin_tasks t JOIN accounts a ON a.id=t.account_id LEFT JOIN account_checkin_results r ON r.account_id=t.account_id AND r.provider=t.provider AND r.checkin_day=$2::date WHERE t.provider=$1 AND t.enabled AND t.schedule_time<=$3 AND a.status=$5 AND a.deleted_at IS NULL AND a.platform=$6 AND a.parent_account_id IS NULL AND (r.account_id IS NULL OR (r.status IN ('retry','running') AND r.attempts<$4 AND r.next_attempt_at<=NOW())) ORDER BY t.account_id LIMIT 10", id, day, now.Format("15:04"), checkinMaxAttempts, StatusActive, p.Platform())
		if err != nil {
			slog.Warn("account check-in due query failed")
			continue
		}
		tasks := make([]CheckinTask, 0)
		for rows.Next() {
			var t CheckinTask
			if err = rows.Scan(&t.AccountID, &t.Provider, &t.Enabled, &t.ScheduleTime); err != nil {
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
			if _, err = s.run(ctx, t, false); err != nil && ctx.Err() == nil {
				slog.Warn("account check-in execution failed", "account_id", t.AccountID)
			}
			// Low-frequency, serial processing, including between accounts.
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}
}
