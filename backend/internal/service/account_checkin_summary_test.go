//go:build unit

package service

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

func TestCheckinSummaryWaitsForAllMembers(t *testing.T) {
	for _, status := range []string{"pending", "queued", "running", CheckinRetry} {
		_, ready := buildCheckinSummary(42, "Daily", "workbuddy", "WorkBuddy", "2026-11-30", []checkinSummaryMember{
			{Name: "Done", Status: CheckinSuccess, Credit: 100},
			{Name: "Waiting", Status: status},
		})
		require.False(t, ready, status)
	}
	_, ready := buildCheckinSummary(42, "Daily", "workbuddy", "WorkBuddy", "2026-11-30", nil)
	require.False(t, ready)
}

func TestCheckinSummaryMixedOutcomes(t *testing.T) {
	event, ready := buildCheckinSummary(42, "Daily", "workbuddy", "WorkBuddy", "2026-11-30", []checkinSummaryMember{
		{Name: "A", Status: CheckinSuccess, Credit: 100},
		{Name: "B", Status: CheckinAlready},
		{Name: "C", Status: CheckinAuthRequired, Detail: "OAuth authorization expired"},
		{Name: "D", Status: checkinSkipped},
	})
	require.True(t, ready)
	require.Equal(t, "checkin:group:workbuddy:42:2026-11-30", event.Key)
	require.Equal(t, NotificationCheckinSummary, event.Type)
	require.True(t, event.CheckinSuccess)
	require.True(t, event.CheckinFailure)
	require.Contains(t, event.Message, "账号：4 个")
	require.Contains(t, event.Message, "成功：1  |  已签：1")
	require.Contains(t, event.Message, "失败：1  |  跳过：1")
	require.Contains(t, event.Message, "本日获得积分：100")
	require.Contains(t, event.Message, "OAuth authorization expired")
	require.Less(t, strings.Index(event.Message, "C ·"), strings.Index(event.Message, "A ·"))
}

func TestCheckinSummaryFlagsAndMessageLimit(t *testing.T) {
	event, ready := buildCheckinSummary(42, "Daily", "workbuddy", "WorkBuddy", "2026-11-30", []checkinSummaryMember{{Name: "A", Status: CheckinAlready}})
	require.True(t, ready)
	require.True(t, event.CheckinSuccess)
	require.False(t, event.CheckinFailure)
	event, ready = buildCheckinSummary(42, "Daily", "workbuddy", "WorkBuddy", "2026-11-30", []checkinSummaryMember{{Name: "B", Status: CheckinFailed}})
	require.True(t, ready)
	require.False(t, event.CheckinSuccess)
	require.True(t, event.CheckinFailure)
	var members []checkinSummaryMember
	for i := 0; i < 300; i++ {
		members = append(members, checkinSummaryMember{Name: fmt.Sprintf("Account %d", i), Status: CheckinFailed, Detail: strings.Repeat("x", 200)})
	}
	event, ready = buildCheckinSummary(42, "Daily", "workbuddy", "WorkBuddy", "2026-11-30", members)
	require.True(t, ready)
	require.Less(t, len([]rune(event.Title+"\n"+event.Message)), 3900)
	require.Contains(t, event.Message, "账号：300 个")
	require.Contains(t, event.Message, "详情见签到记录")
}

func expectCheckinSummarySnapshot(mock sqlmock.Sqlmock, members ...checkinSummaryMember) {
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT name FROM account_checkin_task_groups").WithArgs(int64(42), "workbuddy").WillReturnRows(sqlmock.NewRows([]string{"name"}).AddRow("Daily"))
	rows := sqlmock.NewRows([]string{"name", "status", "credit", "detail"})
	for _, m := range members {
		rows.AddRow(m.Name, m.Status, m.Credit, m.Detail)
	}
	mock.ExpectQuery("SELECT a.name,CASE").WithArgs(int64(42), "2026-11-30", StatusActive, PlatformCodeBuddy).WillReturnRows(rows)
}

func TestCheckinSummaryFinalization(t *testing.T) {
	s, mock := checkinGroupService(t)
	s.notifications = NewNotificationCenter(s.db, checkinNotificationEncryptor{})
	p := s.providers["workbuddy"]
	day := "2026-11-30"
	members := []checkinSummaryMember{{Name: "A", Status: CheckinSuccess, Credit: 100}, {Name: "B", Status: CheckinFailed, Detail: "Failed"}}
	event, _ := buildCheckinSummary(42, "Daily", "workbuddy", p.Label(), day, members)

	// Pending members prevent the task marker and any notification.
	expectCheckinSummarySnapshot(mock, members[0], checkinSummaryMember{Name: "B", Status: CheckinRetry})
	mock.ExpectRollback()
	require.NoError(t, s.finalizeCheckinSummary(context.Background(), p, 42, day))

	// One durable marker and one combined delivery are committed together.
	expectCheckinSummarySnapshot(mock, members...)
	mock.ExpectExec("INSERT INTO account_checkin_group_summaries").WithArgs(int64(42), day).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO notification_center_deliveries").WithArgs(event.Key, event.Type, event.Title, event.Message, true, true).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	require.NoError(t, s.finalizeCheckinSummary(context.Background(), p, 42, day))

	// A concurrent scheduler / subsequent retry cannot enqueue another message.
	expectCheckinSummarySnapshot(mock, members...)
	mock.ExpectExec("INSERT INTO account_checkin_group_summaries").WithArgs(int64(42), day).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()
	require.NoError(t, s.finalizeCheckinSummary(context.Background(), p, 42, day))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCheckinSummaryDisabledNotificationsStillFinalize(t *testing.T) {
	s, mock := checkinGroupService(t)
	s.notifications = NewNotificationCenter(s.db, checkinNotificationEncryptor{})
	p := s.providers["workbuddy"]
	day := "2026-11-30"
	members := []checkinSummaryMember{{Name: "A", Status: CheckinSuccess, Credit: 100}}
	event, _ := buildCheckinSummary(42, "Daily", "workbuddy", p.Label(), day, members)
	expectCheckinSummarySnapshot(mock, members...)
	mock.ExpectExec("INSERT INTO account_checkin_group_summaries").WithArgs(int64(42), day).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO notification_center_deliveries").WithArgs(event.Key, event.Type, event.Title, event.Message, true, false).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()
	require.NoError(t, s.finalizeCheckinSummary(context.Background(), p, 42, day))
	require.NoError(t, mock.ExpectationsWereMet())
}
