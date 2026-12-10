//go:build unit

package service

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

type checkinGroupAccounts struct {
	AccountRepository
	accounts map[int64]*Account
}

func (r checkinGroupAccounts) GetByID(_ context.Context, id int64) (*Account, error) {
	a := r.accounts[id]
	if a == nil {
		return nil, sql.ErrNoRows
	}
	return a, nil
}
func (r checkinGroupAccounts) ListByPlatform(_ context.Context, platform string) ([]Account, error) {
	var out []Account
	for _, a := range r.accounts {
		if a.Platform == platform {
			out = append(out, *a)
		}
	}
	return out, nil
}
func checkinGroupService(t *testing.T) (*AccountCheckinService, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	accounts := checkinGroupAccounts{accounts: map[int64]*Account{
		7: {ID: 7, Name: "first", Platform: PlatformCodeBuddy, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true},
		8: {ID: 8, Name: "second", Platform: PlatformCodeBuddy, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true},
	}}
	return NewAccountCheckinService(db, accounts, nil, NewWorkBuddyCheckinProvider(nil)), mock
}
func TestAccountCheckinGroupCreate(t *testing.T) {
	s, mock := checkinGroupService(t)
	mock.ExpectBegin()
	mock.ExpectQuery("INSERT INTO account_checkin_task_groups").WithArgs("Daily", "workbuddy", true, "08:00").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(42))
	mock.ExpectExec("INSERT INTO account_checkin_task_members").WithArgs(int64(7), int64(42)).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO account_checkin_task_members").WithArgs(int64(8), int64(42)).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	saved, err := s.Save(context.Background(), CheckinTask{Name: "Daily", Provider: "workbuddy", Enabled: true, ScheduleTime: "08:00", AccountIDs: []int64{7, 8}})
	require.NoError(t, err)
	require.Equal(t, int64(42), saved.ID)
	require.Equal(t, []int64{7, 8}, saved.AccountIDs)
	require.NoError(t, mock.ExpectationsWereMet())
}
func TestAccountCheckinGroupRejectsDuplicateMembership(t *testing.T) {
	s, mock := checkinGroupService(t)
	mock.ExpectBegin()
	mock.ExpectQuery("INSERT INTO account_checkin_task_groups").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(42))
	mock.ExpectExec("INSERT INTO account_checkin_task_members").WithArgs(int64(7), int64(42)).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO account_checkin_task_members").WithArgs(int64(8), int64(42)).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectRollback()
	_, err := s.Save(context.Background(), CheckinTask{Name: "Daily", Provider: "workbuddy", ScheduleTime: "08:00", AccountIDs: []int64{7, 8}})
	require.ErrorContains(t, err, "already belongs")
	require.NoError(t, mock.ExpectationsWereMet())
}
func TestAccountCheckinGroupEditMembers(t *testing.T) {
	s, mock := checkinGroupService(t)
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT provider FROM account_checkin_task_groups").WithArgs(int64(42)).WillReturnRows(sqlmock.NewRows([]string{"provider"}).AddRow("workbuddy"))
	mock.ExpectQuery("SELECT account_id FROM account_checkin_task_members").WithArgs(int64(42)).WillReturnRows(sqlmock.NewRows([]string{"account_id"}).AddRow(7).AddRow(9))
	mock.ExpectExec("UPDATE account_checkin_task_groups").WithArgs(int64(42), "Daily", false, "09:30").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO account_checkin_task_members").WithArgs(int64(8), int64(42)).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("DELETE FROM account_checkin_task_members").WithArgs(int64(42), int64(9)).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	_, err := s.Save(context.Background(), CheckinTask{ID: 42, Name: "Daily", Provider: "workbuddy", ScheduleTime: "09:30", AccountIDs: []int64{7, 8}})
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}
func TestAccountCheckinGroupList(t *testing.T) {
	s, mock := checkinGroupService(t)
	mock.ExpectQuery("SELECT id,name,provider,enabled,schedule_time FROM account_checkin_task_groups").WithArgs("workbuddy").WillReturnRows(sqlmock.NewRows([]string{"id", "name", "provider", "enabled", "schedule_time"}).AddRow(42, "Daily", "workbuddy", true, "08:00"))
	mock.ExpectQuery("SELECT g.id,m.account_id,a.name,").WithArgs("workbuddy", sqlmock.AnyArg(), StatusActive, PlatformCodeBuddy, checkinMaxAttempts, AccountTypeOAuth).WillReturnRows(sqlmock.NewRows([]string{"group", "account_id", "name", "status", "credit", "detail", "can_run"}).AddRow(42, 7, "first", "success", 10, "", false).AddRow(42, 8, "second", "pending", 0, "", true))
	page, err := s.List(context.Background())
	require.NoError(t, err)
	require.Len(t, page.Tasks, 1)
	require.Equal(t, []int64{7, 8}, page.Tasks[0].AccountIDs)
	require.Equal(t, "success", page.Tasks[0].Members[0].Status)
	require.Equal(t, "pending", page.Tasks[0].Members[1].Status)
	require.False(t, page.Tasks[0].Members[0].CanRun)
	require.True(t, page.Tasks[0].Members[1].CanRun)
	require.NoError(t, mock.ExpectationsWereMet())
}
func TestAccountCheckinGroupManualQueue(t *testing.T) {
	s, mock := checkinGroupService(t)
	mock.ExpectQuery("SELECT provider FROM account_checkin_task_groups").WithArgs(int64(42)).WillReturnRows(sqlmock.NewRows([]string{"provider"}).AddRow("workbuddy"))
	mock.ExpectQuery("WITH eligible AS").WithArgs(int64(42), sqlmock.AnyArg(), "workbuddy", PlatformCodeBuddy, AccountTypeOAuth, checkinMaxAttempts).WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(2))
	out, err := s.RunManual(context.Background(), 42)
	require.NoError(t, err)
	require.Equal(t, int64(2), out.Queued)
	select {
	case <-s.wake:
	default:
		t.Fatal("scheduler not woken")
	}
	require.NoError(t, mock.ExpectationsWereMet())
}
func TestAccountCheckinGroupDuplicateClaimDoesNotExecute(t *testing.T) {
	s, mock := checkinGroupService(t)
	mock.ExpectQuery("INSERT INTO account_checkin_results").WithArgs(int64(42), int64(7), "2026-11-30", "workbuddy", "08:00", checkinMaxAttempts, StatusActive, PlatformCodeBuddy, AccountTypeOAuth).WillReturnError(sql.ErrNoRows)
	require.NoError(t, s.run(context.Background(), checkinMember{TaskID: 42, AccountID: 7, Provider: "workbuddy"}, "2026-11-30", "08:00"))
	require.NoError(t, mock.ExpectationsWereMet())
}
func TestAccountCheckinGroupValidation(t *testing.T) {
	for _, ids := range [][]int64{nil, {0}, {7, 7}} {
		require.Error(t, validateCheckinTask(CheckinTask{AccountIDs: ids, ScheduleTime: "08:00"}))
	}
	require.Error(t, validateCheckinTask(CheckinTask{AccountIDs: []int64{7}, ScheduleTime: "25:00"}))
	require.NoError(t, validateCheckinTask(CheckinTask{AccountIDs: []int64{7, 8}, ScheduleTime: "08:00"}))
}

func TestAccountCheckinHistoryGroupsCompleteTaskDays(t *testing.T) {
	s, mock := checkinGroupService(t)
	now := time.Date(2026, 11, 30, 3, 30, 0, 0, time.UTC)
	rows := sqlmock.NewRows([]string{"task_id", "task_name", "account_id", "provider", "account_name", "day", "status", "credit", "detail", "attempts", "updated_at"})
	rows.AddRow(42, "Daily snapshot", 7, "workbuddy", "first", "2026-11-30", "success", 100, "Checked in", 2, now)
	rows.AddRow(42, "Daily snapshot", 8, "workbuddy", "second", "2026-11-30", "failed", 0, "Temporary failure", 3, now.Add(-time.Minute))
	rows.AddRow(43, "Removed task", 9, "workbuddy", "third", "2026-11-30", "already", 0, "Already checked in", 1, now.Add(-time.Hour))
	rows.AddRow(42, "Old name", 7, "workbuddy", "first", "2026-11-29", "success", 100, "Checked in", 1, now.Add(-24*time.Hour))
	rows.AddRow(0, "", 20, "workbuddy", "legacy", "2026-11-28", "success", 100, "Checked in", 1, now.Add(-48*time.Hour))
	mock.ExpectQuery("WITH recent AS").WillReturnRows(rows)
	records, err := s.History(context.Background())
	require.NoError(t, err)
	require.Len(t, records, 4)
	require.Len(t, records[0].Members, 2)
	require.Equal(t, int64(42), records[0].TaskID)
	require.Equal(t, "Daily snapshot", records[0].Name)
	require.Equal(t, now, records[0].UpdatedAt)
	require.Equal(t, 3, records[0].Members[1].Attempts)
	require.Equal(t, "Removed task", records[1].Name)
	require.Equal(t, "Old name", records[2].Name)
	require.Zero(t, records[3].TaskID)
	require.Len(t, records[3].Members, 1)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAccountCheckinManualQueueNoEligibleAccounts(t *testing.T) {
	s, mock := checkinGroupService(t)
	mock.ExpectQuery("SELECT provider FROM account_checkin_task_groups").WithArgs(int64(42)).WillReturnRows(sqlmock.NewRows([]string{"provider"}).AddRow("workbuddy"))
	mock.ExpectQuery("WITH eligible AS").WithArgs(int64(42), sqlmock.AnyArg(), "workbuddy", PlatformCodeBuddy, AccountTypeOAuth, checkinMaxAttempts).WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	mock.ExpectQuery("SELECT COALESCE\\(string_agg").WillReturnRows(sqlmock.NewRows([]string{"reason"}).AddRow("Check-in already queued"))
	out, err := s.RunManual(context.Background(), 42)
	require.NoError(t, err)
	require.Zero(t, out.Queued)
	require.Equal(t, "Check-in already queued", out.Reason)
	select {
	case <-s.wake:
		t.Fatal("no eligible accounts must not wake scheduler")
	default:
	}
	require.NoError(t, mock.ExpectationsWereMet())
}

type checkinManualRetryProvider struct {
	AccountCheckinProvider
	calls int
}

func (p *checkinManualRetryProvider) Checkin(context.Context, *Account) CheckinOutcome {
	p.calls++
	return CheckinOutcome{Status: CheckinRetry, Detail: "Temporary provider failure"}
}

func TestAccountCheckinExtraManualAttemptDoesNotRestartAutoRetries(t *testing.T) {
	s, mock := checkinGroupService(t)
	p := &checkinManualRetryProvider{AccountCheckinProvider: s.providers["workbuddy"]}
	s.providers["workbuddy"] = p
	day := "2026-11-30"
	mock.ExpectQuery("INSERT INTO account_checkin_results").WithArgs(int64(42), int64(7), day, "workbuddy", "08:00", checkinMaxAttempts, StatusActive, PlatformCodeBuddy, AccountTypeOAuth).WillReturnRows(sqlmock.NewRows([]string{"attempts", "manual_retry_used", "manual"}).AddRow(2, true, true))
	mock.ExpectExec("UPDATE account_checkin_results SET status").WithArgs(int64(7), "workbuddy", day, 2, CheckinFailed, float64(0), "Temporary provider failure").WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, s.run(context.Background(), checkinMember{TaskID: 42, AccountID: 7, Provider: "workbuddy"}, day, "08:00"))
	require.Equal(t, 1, p.calls)
	require.NoError(t, mock.ExpectationsWereMet())
}
