//go:build unit

package service

import (
	"context"
	"database/sql"
	"testing"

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
		7: {ID: 7, Name: "first", Platform: PlatformCodeBuddy, Type: AccountTypeOAuth, Status: StatusActive},
		8: {ID: 8, Name: "second", Platform: PlatformCodeBuddy, Type: AccountTypeOAuth, Status: StatusActive},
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
	mock.ExpectQuery("SELECT g.id,m.account_id,a.name,").WithArgs("workbuddy", sqlmock.AnyArg(), StatusActive, PlatformCodeBuddy).WillReturnRows(sqlmock.NewRows([]string{"group", "account_id", "name", "status", "credit", "detail"}).AddRow(42, 7, "first", "success", 10, "").AddRow(42, 8, "second", "pending", 0, ""))
	page, err := s.List(context.Background())
	require.NoError(t, err)
	require.Len(t, page.Tasks, 1)
	require.Equal(t, []int64{7, 8}, page.Tasks[0].AccountIDs)
	require.Equal(t, "success", page.Tasks[0].Members[0].Status)
	require.Equal(t, "pending", page.Tasks[0].Members[1].Status)
	require.NoError(t, mock.ExpectationsWereMet())
}
func TestAccountCheckinGroupManualQueue(t *testing.T) {
	s, mock := checkinGroupService(t)
	mock.ExpectQuery("SELECT provider FROM account_checkin_task_groups").WithArgs(int64(42)).WillReturnRows(sqlmock.NewRows([]string{"provider"}).AddRow("workbuddy"))
	mock.ExpectExec("UPDATE account_checkin_task_members m SET manual_requested_day").WithArgs(int64(42), sqlmock.AnyArg(), "workbuddy").WillReturnResult(sqlmock.NewResult(0, 2))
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
	mock.ExpectQuery("INSERT INTO account_checkin_results").WithArgs(int64(42), int64(7), "2026-11-30", "workbuddy", "08:00", checkinMaxAttempts, StatusActive, PlatformCodeBuddy).WillReturnError(sql.ErrNoRows)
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
