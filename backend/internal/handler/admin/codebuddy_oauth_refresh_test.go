//go:build unit

package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// The embedded interface is intentionally nil: either handler using the old
// unconditional UpdateAccount path instead of the guarded renewal fails.
type guardedCodeBuddyAdminStub struct {
	service.AdminService
	input *service.Account
	calls int
}

func (s *guardedCodeBuddyAdminStub) GetAccount(context.Context, int64) (*service.Account, error) {
	return s.input, nil
}
func (s *guardedCodeBuddyAdminStub) RefreshCodeBuddyAccount(ctx context.Context, account *service.Account) (*service.Account, error) {
	s.calls++
	return account, nil
}

func TestCodeBuddyBothAdminHandlersUseGuardedRenewal(t *testing.T) {
	stub := &guardedCodeBuddyAdminStub{input: &service.Account{ID: 42, Platform: service.PlatformCodeBuddy, Type: service.AccountTypeOAuth}}
	updated, _, err := (&AccountHandler{adminService: stub}).refreshSingleAccount(context.Background(), stub.input)
	require.NoError(t, err)
	require.Same(t, stub.input, updated)
	handler := &CodeBuddyOAuthHandler{adminService: stub}
	router := gin.New()
	router.POST("/accounts/:id/renew", handler.RefreshAccountToken)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/accounts/42/renew", nil))
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, 2, stub.calls)
}
