//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

func TestAccountCheckinCandidateDisabledMember(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		schedulable  bool
	}{
		{"inactive", "inactive", true},
		{"disabled", StatusDisabled, true},
		{"scheduling off", StatusActive, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, mock := checkinGroupService(t)
			repo, ok := s.accounts.(checkinGroupAccounts)
			require.True(t, ok)
			a := repo.accounts[8]
			a.Status, a.Schedulable = tc.status, tc.schedulable
			verifyUnavailableCheckinMember(t, s, mock)
		})
	}
}

func verifyUnavailableCheckinMember(t *testing.T, s *AccountCheckinService, mock sqlmock.Sqlmock) {
	t.Helper()
	ctx := context.Background()

	mock.ExpectQuery("SELECT id,name,provider,enabled,schedule_time").WillReturnRows(sqlmock.NewRows([]string{"id", "name", "provider", "enabled", "schedule_time"}).AddRow(42, "Daily", "workbuddy", false, "08:00"))
	mock.ExpectQuery("SELECT g.id,m.account_id,a.name,").WillReturnRows(sqlmock.NewRows([]string{"group", "account_id", "name", "status", "credit", "detail", "can_run"}).AddRow(42, 8, "second", "skipped", 0, "", true))
	page, err := s.List(ctx)
	require.NoError(t, err)
	require.Equal(t, []CheckinAccountOption{{ID: 7, Name: "first", Provider: "workbuddy"}}, page.Accounts)
	require.Len(t, page.Tasks, 1)
	require.Equal(t, []int64{8}, page.Tasks[0].AccountIDs)

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT provider FROM account_checkin_task_groups").WithArgs(int64(42)).WillReturnRows(sqlmock.NewRows([]string{"provider"}).AddRow("workbuddy"))
	mock.ExpectQuery("SELECT account_id FROM account_checkin_task_members").WithArgs(int64(42)).WillReturnRows(sqlmock.NewRows([]string{"account_id"}).AddRow(8))
	mock.ExpectExec("UPDATE account_checkin_task_groups").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	_, err = s.Save(ctx, page.Tasks[0].CheckinTask)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())

	// An existing membership can be retained, but a stale picker cannot add it to a new task.
	mock.ExpectBegin()
	mock.ExpectQuery("INSERT INTO account_checkin_task_groups").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(42))
	mock.ExpectRollback()
	_, err = s.Save(ctx, CheckinTask{Name: "Daily", Provider: "workbuddy", ScheduleTime: "08:00", AccountIDs: []int64{8}})
	require.ErrorContains(t, err, "does not support")
	require.NoError(t, mock.ExpectationsWereMet())
}
