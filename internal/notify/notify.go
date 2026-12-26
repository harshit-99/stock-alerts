// Package notify delivers queued notifications by web push and Telegram.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"

	"stock-alerts/internal/store"
)

const (
	maxAttempts = 8
	pollEvery   = 2 * time.Second
)

type Notifier struct {
	Store        *store.Store
	VAPIDPublic  string
	VAPIDPrivate string
	VAPIDContact string
	Telegram     *Telegram
	PushClient   webpush.HTTPClient
	Now          func() time.Time

	once sync.Once
	wake chan struct{}
}

// permanentError marks failures that retrying won't fix.
type permanentError struct{ msg string }

func (e permanentError) Error() string { return e.msg }

type retryAfterError struct {
	after time.Duration
	msg   string
}

func (e retryAfterError) Error() string { return e.msg }

// EnsureVAPIDKeys loads the web push key pair, creating it on first run.
func EnsureVAPIDKeys(ctx context.Context, st *store.Store) (public, private string, err error) {
	pub, ok1, err := st.GetKV(ctx, "vapid_public")
	if err != nil {
		return "", "", err
	}
	priv, ok2, err := st.GetKV(ctx, "vapid_private")
	if err != nil {
		return "", "", err
	}
	if ok1 && ok2 {
		return pub, priv, nil
	}
	priv, pub, err = webpush.GenerateVAPIDKeys()
	if err != nil {
		return "", "", err
	}
	if err := st.SetKV(ctx, "vapid_public", pub); err != nil {
		return "", "", err
	}
	return pub, priv, st.SetKV(ctx, "vapid_private", priv)
}

func (n *Notifier) wakeCh() chan struct{} {
	n.once.Do(func() { n.wake = make(chan struct{}, 1) })
	return n.wake
}

func (n *Notifier) Wake() {
	select {
	case n.wakeCh() <- struct{}{}:
	default:
	}
}

func (n *Notifier) now() time.Time {
	if n.Now != nil {
		return n.Now()
	}
	return time.Now()
}

func (n *Notifier) Run(ctx context.Context) {
	wake := n.wakeCh()
	t := time.NewTicker(pollEvery)
	defer t.Stop()
	for {
		n.Process(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-wake:
		}
	}
}

// Process sends every notification that is due. Delivery is at-least-once:
// a crash between sending and marking as sent can repeat one message.
func (n *Notifier) Process(ctx context.Context) {
	due, err := n.Store.DueNotifications(ctx, n.now(), 50)
	if err != nil {
		slog.Error("load due notifications", "err", err)
		return
	}
	for _, item := range due {
		if ctx.Err() != nil {
			return
		}
		var sendErr error
		switch item.Channel {
		case "push":
			sendErr = n.sendPush(ctx, item)
		case "telegram":
			sendErr = n.sendTelegram(ctx, item)
		default:
			sendErr = permanentError{"unknown channel " + item.Channel}
		}
		n.record(ctx, item, sendErr)
	}
}

func (n *Notifier) record(ctx context.Context, item store.Notification, sendErr error) {
	var err error
	var perm permanentError
	var ra retryAfterError
	switch {
	case sendErr == nil:
		err = n.Store.MarkSent(ctx, item.ID)
	case errors.As(sendErr, &perm) || item.Attempts+1 >= maxAttempts:
		slog.Warn("notification failed", "id", item.ID, "channel", item.Channel, "err", sendErr)
		err = n.Store.MarkFailed(ctx, item.ID, sendErr.Error())
	default:
		delay := backoff(item.Attempts)
		if errors.As(sendErr, &ra) && ra.after > delay {
			delay = ra.after
		}
		slog.Warn("notification retry", "id", item.ID, "channel", item.Channel, "in", delay, "err", sendErr)
		err = n.Store.MarkRetry(ctx, item.ID, n.now().Add(delay), sendErr.Error())
	}
	if err != nil {
		slog.Error("update notification", "id", item.ID, "err", err)
	}
}

func backoff(attempts int) time.Duration {
	d := 5 * time.Second << attempts
	if d > 10*time.Minute || d <= 0 {
		d = 10 * time.Minute
	}
	return d
}

type pushPayload struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	URL   string `json:"url"`
	Tag   string `json:"tag"`
}

func (n *Notifier) sendPush(ctx context.Context, item store.Notification) error {
	subs, err := n.Store.PushSubscriptions(ctx, item.UserID)
	if err != nil {
		return err
	}
	if len(subs) == 0 {
		return permanentError{"no devices have push enabled"}
	}
	payload, _ := json.Marshal(pushPayload{Title: item.Title, Body: item.Body, URL: "/", Tag: fmt.Sprintf("n%d", item.ID)})
	contact := strings.TrimPrefix(n.VAPIDContact, "mailto:")
	var lastErr error
	delivered := 0
	for _, s := range subs {
		resp, err := webpush.SendNotificationWithContext(ctx, payload, &webpush.Subscription{
			Endpoint: s.Endpoint, Keys: webpush.Keys{P256dh: s.P256dh, Auth: s.Auth},
		}, &webpush.Options{
			HTTPClient: n.PushClient, Subscriber: contact, VAPIDPublicKey: n.VAPIDPublic, VAPIDPrivateKey: n.VAPIDPrivate,
			TTL: 3600, Urgency: webpush.UrgencyHigh,
		})
		if err != nil {
			lastErr = err
			continue
		}
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		switch {
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			delivered++
		case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
			// The browser unsubscribed or the subscription expired.
			n.Store.DeletePushSubscriptionByID(ctx, s.ID)
			lastErr = permanentError{"device subscription expired"}
		default:
			lastErr = fmt.Errorf("push service HTTP %d", resp.StatusCode)
		}
	}
	if delivered > 0 {
		return nil
	}
	return lastErr
}

func (n *Notifier) sendTelegram(ctx context.Context, item store.Notification) error {
	if n.Telegram == nil {
		return permanentError{"Telegram bot not configured"}
	}
	st, err := n.Store.Settings(ctx, item.UserID)
	if err != nil {
		return err
	}
	if st.TelegramChatID == "" {
		return permanentError{"Telegram not linked"}
	}
	return n.Telegram.SendMessage(ctx, st.TelegramChatID, item.Title+"\n"+item.Body)
}

// Telegram is a minimal Bot API client.
type Telegram struct {
	Token   string
	BaseURL string
	Client  *http.Client
}

func NewTelegram(token string) *Telegram {
	return &Telegram{Token: token, BaseURL: "https://api.telegram.org", Client: &http.Client{Timeout: 15 * time.Second}}
}

type tgResponse struct {
	OK          bool            `json:"ok"`
	Description string          `json:"description"`
	Result      json.RawMessage `json:"result"`
	Parameters  struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

func (t *Telegram) call(ctx context.Context, method string, params any, out any) error {
	body, _ := json.Marshal(params)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.BaseURL+"/bot"+t.Token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.Client.Do(req)
	if err != nil {
		// The URL contains the bot token, so don't include it in errors.
		return fmt.Errorf("telegram %s: request failed", method)
	}
	defer resp.Body.Close()
	var r tgResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&r); err != nil {
		return fmt.Errorf("telegram %s: HTTP %d", method, resp.StatusCode)
	}
	if !r.OK {
		msg := fmt.Sprintf("telegram %s: %s", method, r.Description)
		switch {
		case resp.StatusCode == http.StatusTooManyRequests:
			return retryAfterError{after: time.Duration(r.Parameters.RetryAfter) * time.Second, msg: msg}
		case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized:
			return permanentError{msg}
		}
		return errors.New(msg)
	}
	if out != nil {
		return json.Unmarshal(r.Result, out)
	}
	return nil
}

func (t *Telegram) SendMessage(ctx context.Context, chatID, text string) error {
	return t.call(ctx, "sendMessage", map[string]any{"chat_id": chatID, "text": text, "disable_web_page_preview": true}, nil)
}

func (t *Telegram) BotUsername(ctx context.Context) (string, error) {
	var me struct {
		Username string `json:"username"`
	}
	err := t.call(ctx, "getMe", map[string]any{}, &me)
	return me.Username, err
}

// LinkPendingChats reads recent bot messages and links any chat that sent a
// pending link code. All codes are matched in one pass because reading
// updates acknowledges them, so they can only be seen once.
func (t *Telegram) LinkPendingChats(ctx context.Context, st *store.Store) error {
	offset, _, err := st.GetKV(ctx, "telegram_offset")
	if err != nil {
		return err
	}
	params := map[string]any{"timeout": 0, "allowed_updates": []string{"message"}}
	if offset != "" {
		params["offset"] = json.Number(offset)
	}
	var updates []struct {
		UpdateID int64 `json:"update_id"`
		Message  *struct {
			Text string `json:"text"`
			Chat struct {
				ID   int64  `json:"id"`
				Type string `json:"type"`
			} `json:"chat"`
		} `json:"message"`
	}
	if err := t.call(ctx, "getUpdates", params, &updates); err != nil {
		return err
	}
	codes, err := st.PendingTelegramCodes(ctx)
	if err != nil {
		return err
	}
	var maxID int64
	for _, u := range updates {
		maxID = max(maxID, u.UpdateID)
		if u.Message == nil || u.Message.Chat.Type != "private" {
			continue
		}
		text := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(u.Message.Text), "/start"))
		if userID, ok := codes[text]; ok {
			if err := st.SetTelegramChat(ctx, userID, fmt.Sprint(u.Message.Chat.ID)); err != nil {
				return err
			}
			delete(codes, text)
		}
	}
	if maxID > 0 {
		return st.SetKV(ctx, "telegram_offset", fmt.Sprint(maxID+1))
	}
	return nil
}
