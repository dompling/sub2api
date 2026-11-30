//go:build unit

package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

type checkinNotificationEncryptor struct{}

func (checkinNotificationEncryptor) Encrypt(s string) (string, error) { return "encrypted:" + s, nil }
func (checkinNotificationEncryptor) Decrypt(s string) (string, error) {
	return strings.TrimPrefix(s, "encrypted:"), nil
}

type checkinNotificationTransport func(*http.Request) (*http.Response, error)

func (f checkinNotificationTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNotificationCenterTelegramDelivery(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	token := "123456:abcdefghijklmnopqrstuvwxyz012345"
	mock.ExpectQuery("SELECT telegram_enabled,telegram_token_ciphertext,telegram_chat_id FROM notification_center_settings WHERE id=1 AND revision=").WithArgs(int64(1)).WillReturnRows(sqlmock.NewRows([]string{"enabled", "token", "chat"}).AddRow(true, "encrypted:"+token, "-100123"))
	center := NewNotificationCenter(db, checkinNotificationEncryptor{})
	center.client.Transport = checkinNotificationTransport(func(r *http.Request) (*http.Response, error) {
		require.Equal(t, "api.telegram.org", r.URL.Host)
		require.Equal(t, "/bot"+token+"/sendMessage", r.URL.Path)
		require.Equal(t, http.MethodPost, r.Method)
		var data map[string]string
		require.NoError(t, json.NewDecoder(r.Body).Decode(&data))
		require.Equal(t, "-100123", data["chat_id"])
		require.Equal(t, "test message", data["text"])
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true}`)), Header: make(http.Header)}, nil
	})
	require.NoError(t, center.sendTelegram(context.Background(), 1, "test message"))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestNotificationCenterDoesNotSendAfterDestinationChange(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	mock.ExpectQuery("SELECT telegram_enabled,telegram_token_ciphertext,telegram_chat_id FROM notification_center_settings WHERE id=1 AND revision=").WithArgs(int64(1)).WillReturnError(sql.ErrNoRows)
	center := NewNotificationCenter(db, checkinNotificationEncryptor{})
	center.client.Transport = checkinNotificationTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("must not send to changed destination")
		return nil, nil
	})
	require.Error(t, center.sendTelegram(context.Background(), 1, "private notification"))
	require.NoError(t, mock.ExpectationsWereMet())
}
