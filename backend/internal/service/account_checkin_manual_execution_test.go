//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

type manualExecutionProbe struct {
	AccountCheckinProvider
	called bool
}

func (p *manualExecutionProbe) Checkin(ctx context.Context, a *Account) CheckinOutcome {
	p.called = true
	if !oauthRefreshAccountAllowed(ctx, a) {
		return CheckinOutcome{Status: CheckinAuthRequired}
	}
	return CheckinOutcome{Status: CheckinSuccess}
}

func TestAccountCheckinDisabledMemberExecution(t *testing.T) {
	for _, tc := range []struct {
		name           string
		manual         bool
		status, detail string
	}{
		{"claimed manual request", true, CheckinSuccess, ""},
		{"disabled after automatic claim", false, CheckinFailed, "Automatic check-in skipped: account disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, mock := checkinGroupService(t)
			a := s.accounts.(checkinGroupAccounts).accounts[7]
			a.Status = StatusDisabled
			p := &manualExecutionProbe{AccountCheckinProvider: s.providers["workbuddy"]}
			s.providers["workbuddy"] = p
			mock.ExpectQuery("INSERT INTO account_checkin_results").WillReturnRows(sqlmock.NewRows([]string{"attempts", "manual_retry_used", "manual"}).AddRow(1, false, tc.manual))
			mock.ExpectExec("UPDATE account_checkin_results SET status").WithArgs(int64(7), "workbuddy", "2026-11-30", 1, tc.status, float64(0), tc.detail).WillReturnResult(sqlmock.NewResult(0, 1))
			require.NoError(t, s.run(context.Background(), checkinMember{42, 7, "workbuddy"}, "2026-11-30", "08:00"))
			require.Equal(t, tc.manual, p.called)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestManualCheckinRefreshBoundToPrimaryCodeBuddyAccount(t *testing.T) {
	a := &Account{ID: 7, Platform: PlatformCodeBuddy, Type: AccountTypeOAuth, Status: StatusDisabled}
	ctx := context.WithValue(context.Background(), manualWorkBuddyCheckinKey{}, int64(7))
	require.False(t, oauthRefreshAccountAllowed(context.Background(), a))
	require.True(t, oauthRefreshAccountAllowed(ctx, a))
	a.ID = 8
	require.False(t, oauthRefreshAccountAllowed(ctx, a))
	a.ID = 7
	parent := int64(9)
	a.ParentAccountID = &parent
	require.False(t, oauthRefreshAccountAllowed(ctx, a))
	a.ParentAccountID = nil
	a.Platform = PlatformOpenAI
	require.False(t, oauthRefreshAccountAllowed(ctx, a))
}
