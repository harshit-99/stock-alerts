package notify

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"stock-alerts/internal/store"
)

func setup(t *testing.T) (*store.Store, int64) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	res, err := st.DB.Exec(`INSERT INTO users(username, password_hash, created_at) VALUES('me', 'x', 0)`)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return st, id
}

func browserKeys(t *testing.T) (p256dh, auth string) {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	a := make([]byte, 16)
	rand.Read(a)
	return base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes()), base64.RawURLEncoding.EncodeToString(a)
}

func status(t *testing.T, st *store.Store, id int64) (string, int, string) {
	t.Helper()
	var s, e string
	var attempts int
	if err := st.DB.QueryRow(`SELECT status, attempts, COALESCE(last_error, '') FROM notifications WHERE id = ?`, id).Scan(&s, &attempts, &e); err != nil {
		t.Fatal(err)
	}
	return s, attempts, e
}

func TestPushDeliveryAndExpiredDevice(t *testing.T) {
	st, uid := setup(t)
	ctx := context.Background()
	var gone atomic.Bool
	var gotAuth, gotUrgency string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotUrgency = r.Header.Get("Authorization"), r.Header.Get("Urgency")
		if gone.Load() {
			w.WriteHeader(http.StatusGone)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	pub, priv, err := EnsureVAPIDKeys(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	p256dh, auth := browserKeys(t)
	if err := st.SavePushSubscription(ctx, store.PushSubscription{UserID: uid, Endpoint: srv.URL + "/sub/1", P256dh: p256dh, Auth: auth}); err != nil {
		t.Fatal(err)
	}
	n := &Notifier{Store: st, VAPIDPublic: pub, VAPIDPrivate: priv, VAPIDContact: "mailto:me@example.com", PushClient: srv.Client()}

	if _, err := st.Enqueue(ctx, uid, "NIFTY ▼ 1%", "body", store.DeliveryOptions{}); err != nil {
		t.Fatal(err)
	}
	n.Process(ctx)
	if s, _, e := status(t, st, 1); s != "sent" {
		t.Fatalf("status %s (%s)", s, e)
	}
	if !strings.HasPrefix(gotAuth, "vapid t=") || gotUrgency != "high" {
		t.Errorf("auth %q urgency %q", gotAuth, gotUrgency)
	}

	gone.Store(true)
	st.Enqueue(ctx, uid, "again", "body", store.DeliveryOptions{})
	n.Process(ctx)
	if s, _, _ := status(t, st, 2); s != "failed" {
		t.Fatalf("expired device: status %s, want failed", s)
	}
	if subs, _ := st.PushSubscriptions(ctx, uid); len(subs) != 0 {
		t.Fatal("expired subscription should be removed")
	}
}

func TestVAPIDKeysPersist(t *testing.T) {
	st, _ := setup(t)
	ctx := context.Background()
	a, _, _ := EnsureVAPIDKeys(ctx, st)
	b, _, _ := EnsureVAPIDKeys(ctx, st)
	if a == "" || a != b {
		t.Fatalf("keys changed between runs: %q %q", a, b)
	}
}

func TestTelegramRetryThenSuccess(t *testing.T) {
	st, uid := setup(t)
	ctx := context.Background()
	var calls atomic.Int32
	var gotText string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/sendMessage") {
			t.Errorf("path %s", r.URL.Path)
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			w.Write([]byte(`{"ok":false,"description":"Internal Server Error"}`))
			return
		}
		buf := make([]byte, 1024)
		k, _ := r.Body.Read(buf)
		gotText = string(buf[:k])
		w.Write([]byte(`{"ok":true,"result":{}}`))
	}))
	defer srv.Close()
	if err := st.SetTelegramChat(ctx, uid, "12345"); err != nil {
		t.Fatal(err)
	}
	// Slightly ahead so the just-queued message is due on the first pass.
	now := time.Now().Add(time.Second)
	tg := NewTelegram("TOKEN")
	tg.BaseURL = srv.URL
	n := &Notifier{Store: st, Telegram: tg, Now: func() time.Time { return now }}
	if c, err := st.Enqueue(ctx, uid, "Title", "Body", store.DeliveryOptions{TelegramAvailable: true}); err != nil || c != 1 {
		t.Fatalf("enqueue %d %v", c, err)
	}
	n.Process(ctx)
	if s, attempts, _ := status(t, st, 1); s != "pending" || attempts != 1 {
		t.Fatalf("after failure: %s attempts %d", s, attempts)
	}
	n.Process(ctx) // backoff not elapsed yet
	if calls.Load() != 1 {
		t.Fatalf("retried too early: %d calls", calls.Load())
	}
	now = now.Add(time.Minute)
	n.Process(ctx)
	if s, _, _ := status(t, st, 1); s != "sent" {
		t.Fatalf("status %s", s)
	}
	if !strings.Contains(gotText, `"chat_id":"12345"`) || !strings.Contains(gotText, `Title\nBody`) {
		t.Errorf("message %s", gotText)
	}
}

func TestTelegramPermanentFailureAndErrorsHideToken(t *testing.T) {
	st, uid := setup(t)
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"ok":false,"description":"Forbidden: bot was blocked by the user"}`))
	}))
	defer srv.Close()
	st.SetTelegramChat(ctx, uid, "1")
	tg := NewTelegram("SECRET-TOKEN")
	tg.BaseURL = srv.URL
	n := &Notifier{Store: st, Telegram: tg}
	st.Enqueue(ctx, uid, "t", "b", store.DeliveryOptions{TelegramAvailable: true})
	n.Process(ctx)
	s, _, e := status(t, st, 1)
	if s != "failed" || !strings.Contains(e, "blocked") {
		t.Fatalf("status %s err %s", s, e)
	}

	tg.BaseURL = "http://127.0.0.1:1" // connection refused
	err := tg.SendMessage(ctx, "1", "x")
	if err == nil || strings.Contains(err.Error(), "SECRET-TOKEN") {
		t.Fatalf("error leaks token or is nil: %v", err)
	}
}

func TestTelegramLinking(t *testing.T) {
	st, uid := setup(t)
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"ok":true,"result":[
			{"update_id":10,"message":{"text":"/start wrongcode","chat":{"id":1,"type":"private"}}},
			{"update_id":11,"message":{"text":"/start abc123","chat":{"id":4242,"type":"group"}}},
			{"update_id":12,"message":{"text":"/start abc123","chat":{"id":777,"type":"private"}}}]}`))
	}))
	defer srv.Close()
	st.SetTelegramLinkCode(ctx, uid, "abc123")
	tg := NewTelegram("T")
	tg.BaseURL = srv.URL
	if err := tg.LinkPendingChats(ctx, st); err != nil {
		t.Fatal(err)
	}
	s, _ := st.Settings(ctx, uid)
	if s.TelegramChatID != "777" || !s.TelegramEnabled || s.TelegramLinkCode != "" {
		t.Fatalf("settings %+v", s)
	}
	if off, _, _ := st.GetKV(ctx, "telegram_offset"); off != "13" {
		t.Fatalf("offset %s", off)
	}
}

func TestBackoffCaps(t *testing.T) {
	if backoff(0) != 5*time.Second || backoff(3) != 40*time.Second || backoff(20) != 10*time.Minute {
		t.Fatal("unexpected backoff")
	}
}
