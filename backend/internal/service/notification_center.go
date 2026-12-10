package service

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	NotificationCheckinSuccess = "account.checkin.success"
	NotificationCheckinFailure = "account.checkin.failure"
	NotificationCheckinSummary = "account.checkin.summary"
	notificationTest           = "notification.test"
)

// NotificationCenter is the common administrative event delivery service.
// User-specific transactional email must keep its recipient and privacy rules.
type NotificationCenter struct {
	db        *sql.DB
	encryptor SecretEncryptor
	client    *http.Client
	startOnce sync.Once
	cancel    context.CancelFunc
	done      chan struct{}
}

type NotificationSettings struct {
	TelegramEnabled    bool   `json:"telegram_enabled"`
	TelegramConfigured bool   `json:"telegram_configured"`
	TelegramChatID     string `json:"telegram_chat_id"`
	CheckinSuccess     bool   `json:"checkin_success"`
	CheckinFailure     bool   `json:"checkin_failure"`
}
type NotificationSettingsUpdate struct {
	TelegramEnabled bool   `json:"telegram_enabled"`
	TelegramToken   string `json:"telegram_token"`
	TelegramChatID  string `json:"telegram_chat_id"`
	ClearToken      bool   `json:"clear_token"`
	CheckinSuccess  bool   `json:"checkin_success"`
	CheckinFailure  bool   `json:"checkin_failure"`
}
type NotificationDelivery struct {
	ID        int64     `json:"id"`
	Event     string    `json:"event"`
	Channel   string    `json:"channel"`
	Title     string    `json:"title"`
	Status    string    `json:"status"`
	Detail    string    `json:"detail"`
	CreatedAt time.Time `json:"created_at"`
}
type NotificationEvent struct {
	Key            string
	Type           string
	Title          string
	Message        string
	CheckinSuccess bool
	CheckinFailure bool
}
type notificationExec interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

var telegramTokenPattern = regexp.MustCompile(`^[0-9]{5,20}:[A-Za-z0-9_-]{20,128}$`)
var telegramChatPattern = regexp.MustCompile(`^(?:-?[0-9]{1,20}|@[A-Za-z0-9_]{5,32})$`)

func NewNotificationCenter(db *sql.DB, encryptor SecretEncryptor) *NotificationCenter {
	return &NotificationCenter{db: db, encryptor: encryptor, client: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, done: make(chan struct{})}
}
func ProvideNotificationCenter(db *sql.DB, encryptor SecretEncryptor) *NotificationCenter {
	s := NewNotificationCenter(db, encryptor)
	s.Start()
	return s
}
func (s *NotificationCenter) GetSettings(ctx context.Context) (NotificationSettings, error) {
	var v NotificationSettings
	err := s.db.QueryRowContext(ctx, "SELECT telegram_enabled, telegram_token_ciphertext <> '', telegram_chat_id, checkin_success, checkin_failure FROM notification_center_settings WHERE id=1").Scan(&v.TelegramEnabled, &v.TelegramConfigured, &v.TelegramChatID, &v.CheckinSuccess, &v.CheckinFailure)
	return v, err
}
func (s *NotificationCenter) UpdateSettings(ctx context.Context, v NotificationSettingsUpdate) error {
	token := strings.TrimSpace(v.TelegramToken)
	chat := strings.TrimSpace(v.TelegramChatID)
	if chat != "" && !telegramChatPattern.MatchString(chat) {
		return errors.New("invalid Telegram chat ID")
	}
	if v.ClearToken && token != "" {
		return errors.New("cannot replace and clear token together")
	}
	var ciphertext string
	if token != "" {
		if !telegramTokenPattern.MatchString(token) {
			return errors.New("invalid Telegram Bot Token")
		}
		var err error
		ciphertext, err = s.encryptor.Encrypt(token)
		if err != nil {
			return errors.New("unable to encrypt Telegram Bot Token")
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var old string
	if err = tx.QueryRowContext(ctx, "SELECT telegram_token_ciphertext FROM notification_center_settings WHERE id=1 FOR UPDATE").Scan(&old); err != nil {
		return err
	}
	if token == "" && !v.ClearToken {
		ciphertext = old
	}
	if v.TelegramEnabled && (ciphertext == "" || chat == "") {
		return errors.New("both Telegram bot token and chat ID are required")
	}
	_, err = tx.ExecContext(ctx, "UPDATE notification_center_settings SET telegram_enabled=$1, telegram_token_ciphertext=$2, telegram_chat_id=$3, checkin_success=$4, checkin_failure=$5, revision=CASE WHEN telegram_enabled IS DISTINCT FROM $1 OR telegram_token_ciphertext IS DISTINCT FROM $2 OR telegram_chat_id IS DISTINCT FROM $3 THEN revision+1 ELSE revision END, updated_at=NOW() WHERE id=1", v.TelegramEnabled, ciphertext, chat, v.CheckinSuccess, v.CheckinFailure)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// enqueue records the notification in the same transaction as the source event.
// It never calls a remote notification provider on a check-in or request path.
func (s *NotificationCenter) enqueue(ctx context.Context, q notificationExec, event NotificationEvent) error {
	_, err := q.ExecContext(ctx, "INSERT INTO notification_center_deliveries(event_key,event_type,channel,title,message,status,settings_revision) SELECT NULLIF($1,''),$2,'telegram',$3,$4,'pending',revision FROM notification_center_settings WHERE id=1 AND telegram_enabled AND (($2='account.checkin.success' AND checkin_success) OR ($2='account.checkin.failure' AND checkin_failure) OR ($2='account.checkin.summary' AND (($5 AND checkin_success) OR ($6 AND checkin_failure))) OR $2='notification.test') ON CONFLICT (event_key) DO NOTHING", event.Key, event.Type, event.Title, event.Message, event.CheckinSuccess, event.CheckinFailure)
	return err
}

// Enqueue is the public entry point for administrative events.
func (s *NotificationCenter) Enqueue(ctx context.Context, event NotificationEvent) error {
	return s.enqueue(ctx, s.db, event)
}
func (s *NotificationCenter) Test(ctx context.Context) error {
	v, err := s.GetSettings(ctx)
	if err != nil {
		return err
	}
	if !v.TelegramEnabled || !v.TelegramConfigured {
		return errors.New("enable and save Telegram settings first")
	}
	return s.Enqueue(ctx, NotificationEvent{Type: notificationTest, Title: "Sub2API", Message: "Notification channel test"})
}
func (s *NotificationCenter) History(ctx context.Context) ([]NotificationDelivery, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id,event_type,channel,title,status,detail,created_at FROM notification_center_deliveries ORDER BY id DESC LIMIT 100")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]NotificationDelivery, 0)
	for rows.Next() {
		var d NotificationDelivery
		if err = rows.Scan(&d.ID, &d.Event, &d.Channel, &d.Title, &d.Status, &d.Detail, &d.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
func (s *NotificationCenter) Start() {
	s.startOnce.Do(func() {
		ctx, cancel := context.WithCancel(context.Background())
		s.cancel = cancel
		go func() {
			defer close(s.done)
			ticker := time.NewTicker(15 * time.Second)
			defer ticker.Stop()
			for {
				if err := s.drain(ctx); err != nil && ctx.Err() == nil {
					slog.Warn("notification center delivery cycle failed")
				}
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		}()
	})
}
func (s *NotificationCenter) Stop() {
	if s.cancel != nil {
		s.cancel()
		<-s.done
	}
}
func (s *NotificationCenter) drain(ctx context.Context) error {
	// A crashed process may already have delivered a message. Do not blindly
	// resend an ambiguous delivery; expose its result in the delivery log.
	if _, err := s.db.ExecContext(ctx, "UPDATE notification_center_deliveries SET status='failed',detail='Delivery interrupted; outcome unknown',updated_at=NOW() WHERE status='sending' AND updated_at < NOW()-INTERVAL '2 minutes'"); err != nil {
		return err
	}
	for i := 0; i < 10 && ctx.Err() == nil; i++ {
		var id, revision int64
		var title, message string
		err := s.db.QueryRowContext(ctx, "UPDATE notification_center_deliveries SET status='sending',updated_at=NOW() WHERE id=(SELECT id FROM notification_center_deliveries WHERE status='pending' ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED) RETURNING id,title,message,settings_revision").Scan(&id, &title, &message, &revision)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		sendCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		err = s.sendTelegram(sendCtx, revision, title+"\n"+message)
		cancel()
		status, detail := "sent", ""
		if err != nil {
			status, detail = "failed", err.Error()
		}
		saveCtx, saveCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, err = s.db.ExecContext(saveCtx, "UPDATE notification_center_deliveries SET status=$2,detail=$3,updated_at=NOW() WHERE id=$1 AND status='sending'", id, status, detail)
		saveCancel()
		if err != nil {
			return err
		}
	}
	return nil
}
func (s *NotificationCenter) sendTelegram(ctx context.Context, revision int64, message string) error {
	var enabled bool
	var cipher, chat string
	if err := s.db.QueryRowContext(ctx, "SELECT telegram_enabled,telegram_token_ciphertext,telegram_chat_id FROM notification_center_settings WHERE id=1 AND revision=$1", revision).Scan(&enabled, &cipher, &chat); err != nil {
		return errors.New("notification settings unavailable")
	}
	if !enabled || cipher == "" || chat == "" {
		return errors.New("notification channel disabled or incomplete")
	}
	token, err := s.encryptor.Decrypt(cipher)
	if err != nil || !telegramTokenPattern.MatchString(token) {
		return errors.New("configured Telegram bot token unavailable")
	}
	// Use a fixed HTTPS endpoint, never follow redirects or log token-bearing URLs.
	if r := []rune(message); len(r) > 3900 {
		message = string(r[:3900])
	}
	data, err := json.Marshal(map[string]string{"chat_id": chat, "text": message})
	if err != nil {
		return errors.New("unable to encode notification")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+token+"/sendMessage", bytes.NewReader(data))
	if err != nil {
		return errors.New("unable to create Telegram request")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return errors.New("could not connect to Telegram")
	}
	defer func() { _ = resp.Body.Close() }()
	var result struct {
		OK bool `json:"ok"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&result); err != nil || resp.StatusCode != http.StatusOK || !result.OK {
		return fmt.Errorf("could not deliver Telegram notification (HTTP %d)", resp.StatusCode)
	}
	return nil
}
