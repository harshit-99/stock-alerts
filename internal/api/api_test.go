package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"stock-alerts/internal/auth"
	"stock-alerts/internal/feed"
	"stock-alerts/internal/notify"
	"stock-alerts/internal/store"
)

type client struct {
	t   *testing.T
	srv *httptest.Server
	hc  *http.Client
}

func (c *client) do(method, path, body string, headers ...string) (int, map[string]any) {
	c.t.Helper()
	req, _ := http.NewRequest(method, c.srv.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func setup(t *testing.T) (*client, *store.Store) {
	t.Helper()
	auth.BcryptCost = 4
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	a := auth.New(st, false, false)
	if _, err := a.CreateUser(ctx, "harsh", "correct-horse-battery"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertInstruments(ctx, feed.Defaults()); err != nil {
		t.Fatal(err)
	}
	s := &Server{Store: st, Auth: a, Pollers: map[string]*feed.Poller{}, Notifier: &notify.Notifier{Store: st},
		Fake: feed.NewFakeMarket(), WebDir: t.TempDir()}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	return &client{t: t, srv: srv, hc: &http.Client{Jar: jar}}, st
}

func TestRequiresLogin(t *testing.T) {
	c, _ := setup(t)
	for _, p := range []string{"/api/me", "/api/dashboard", "/api/rules", "/api/settings", "/api/alerts"} {
		if code, _ := c.do("GET", p, ""); code != http.StatusUnauthorized {
			t.Errorf("%s: %d, want 401", p, code)
		}
	}
	if code, _ := c.do("POST", "/api/login", `{"username":"harsh","password":"wrong-password"}`); code != http.StatusUnauthorized {
		t.Fatalf("bad password: %d", code)
	}
	if code, _ := c.do("POST", "/api/login", `{"username":"harsh","password":"correct-horse-battery"}`); code != http.StatusNoContent {
		t.Fatalf("login: %d", code)
	}
	if code, body := c.do("GET", "/api/me", ""); code != 200 || body["user"].(map[string]any)["username"] != "harsh" {
		t.Fatalf("me: %d %v", code, body)
	}
	c.do("POST", "/api/logout", "")
	if code, _ := c.do("GET", "/api/me", ""); code != http.StatusUnauthorized {
		t.Fatalf("after logout: %d", code)
	}
}

func TestLoginRateLimit(t *testing.T) {
	c, _ := setup(t)
	for range 10 {
		c.do("POST", "/api/login", `{"username":"harsh","password":"nope-nope-nope"}`)
	}
	if code, _ := c.do("POST", "/api/login", `{"username":"harsh","password":"correct-horse-battery"}`); code != http.StatusTooManyRequests {
		t.Fatalf("got %d, want 429 after repeated failures", code)
	}
}

func TestCrossSiteBlocked(t *testing.T) {
	c, _ := setup(t)
	c.do("POST", "/api/login", `{"username":"harsh","password":"correct-horse-battery"}`)
	code, _ := c.do("POST", "/api/rules", `{"instrument_id":"US:AAPL","pct":2,"baseline":"prev_close"}`,
		"Origin", "https://evil.example")
	if code != http.StatusForbidden {
		t.Fatalf("cross-site POST: %d, want 403", code)
	}
	code, _ = c.do("POST", "/api/rules", `{"instrument_id":"US:AAPL","pct":2,"baseline":"prev_close"}`,
		"Origin", c.srv.URL)
	if code != http.StatusCreated {
		t.Fatalf("same-origin POST: %d, want 201", code)
	}
}

func TestWatchlistAndRules(t *testing.T) {
	c, st := setup(t)
	c.do("POST", "/api/login", `{"username":"harsh","password":"correct-horse-battery"}`)

	if code, _ := c.do("POST", "/api/watchlist", `{"instrument_id":"NSE_INDEX|Nifty 50","default_alert":true}`); code != 204 {
		t.Fatalf("add watch: %d", code)
	}
	if code, _ := c.do("POST", "/api/watchlist", `{"instrument_id":"NOT|REAL"}`); code != 400 {
		t.Fatalf("unknown instrument: %d", code)
	}
	var drop float64
	if err := st.DB.QueryRow(`SELECT drop_pct FROM rules WHERE instrument_id = 'NSE_INDEX|Nifty 50'`).Scan(&drop); err != nil || drop != 1 {
		t.Fatalf("default index rule drop %v err %v", drop, err)
	}

	bad := []string{
		`{"instrument_id":"US:TSLA","pct":0,"baseline":"prev_close"}`,
		`{"instrument_id":"US:TSLA","pct":2,"baseline":"fixed"}`,
		`{"instrument_id":"US:TSLA","pct":2,"baseline":"weird"}`,
		`{"instrument_id":"US:TSLA","direction":"up","pct":2,"baseline":"day_high"}`,
		`{"instrument_id":"US:TSLA","direction":"sideways","pct":2,"baseline":"prev_close"}`,
		`{"instrument_id":"US:TSLA","mode":"price","direction":"up"}`,
		`{"instrument_id":"US:TSLA","mode":"price","direction":"up","ref_price":-5}`,
	}
	for _, b := range bad {
		if code, _ := c.do("POST", "/api/rules", b); code != 400 {
			t.Errorf("%s: %d, want 400", b, code)
		}
	}
	code, body := c.do("POST", "/api/rules", `{"instrument_id":"US:TSLA","pct":4,"baseline":"fixed","ref_price":300}`)
	if code != 201 {
		t.Fatalf("create rule: %d %v", code, body)
	}
	id := int(body["id"].(float64))

	// Creating a rule also puts the stock on the dashboard.
	_, dash := c.do("GET", "/api/dashboard", "")
	if items := dash["items"].([]any); len(items) != 2 {
		t.Fatalf("dashboard items %d, want 2", len(items))
	}

	if code, _ := c.do("PUT", "/api/rules/"+itoa(id), `{"pct":5,"baseline":"prev_close","enabled":false}`); code != 204 {
		t.Fatalf("update: %d", code)
	}
	var version, enabled int
	st.DB.QueryRow(`SELECT version, enabled FROM rules WHERE id = ?`, id).Scan(&version, &enabled)
	if version != 2 || enabled != 0 {
		t.Fatalf("version %d enabled %d", version, enabled)
	}
	if code, _ := c.do("DELETE", "/api/watchlist?instrument_id=US:TSLA", ""); code != 204 {
		t.Fatalf("remove: %d", code)
	}
	var n int
	st.DB.QueryRow(`SELECT COUNT(*) FROM rules WHERE instrument_id = 'US:TSLA'`).Scan(&n)
	if n != 0 {
		t.Fatal("removing from watchlist should delete its rules")
	}
}

func TestRiseAndTargetRules(t *testing.T) {
	c, st := setup(t)
	c.do("POST", "/api/login", `{"username":"harsh","password":"correct-horse-battery"}`)
	if code, body := c.do("POST", "/api/rules", `{"instrument_id":"US:NVDA","direction":"up","pct":5,"baseline":"prev_close"}`); code != 201 {
		t.Fatalf("rise rule: %d %v", code, body)
	}
	// A target ignores any percentage or baseline sent with it.
	if code, body := c.do("POST", "/api/rules", `{"instrument_id":"US:NVDA","direction":"down","mode":"price","ref_price":120,"pct":9,"baseline":"day_high"}`); code != 201 {
		t.Fatalf("target rule: %d %v", code, body)
	}
	rows, err := st.DB.Query(`SELECT direction, mode, drop_pct, baseline, COALESCE(ref_price, 0) FROM rules WHERE instrument_id = 'US:NVDA' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var dir, mode, base string
		var pct, ref float64
		rows.Scan(&dir, &mode, &pct, &base, &ref)
		got = append(got, dir+" "+mode+" "+strconv.FormatFloat(pct, 'f', -1, 64)+" "+base+" "+strconv.FormatFloat(ref, 'f', -1, 64))
	}
	want := []string{"up percent 5 prev_close 0", "down price 0 fixed 120"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("stored %v, want %v", got, want)
	}
}

func TestNewsEndpoint(t *testing.T) {
	c, _ := setup(t)
	if code, _ := c.do("GET", "/api/news?instrument_id=US:AAPL", ""); code != http.StatusUnauthorized {
		t.Fatalf("news without login: %d", code)
	}
	c.do("POST", "/api/login", `{"username":"harsh","password":"correct-horse-battery"}`)
	if code, _ := c.do("GET", "/api/news?instrument_id=NOT|REAL", ""); code != 400 {
		t.Fatalf("unknown instrument: %d", code)
	}
	code, body := c.do("GET", "/api/news?instrument_id="+url.QueryEscape("NSE_INDEX|Nifty 50"), "")
	if code != 200 || body["available"] != false {
		t.Fatalf("index news: %d %v", code, body)
	}
}

func TestOtherUsersRulesAreHidden(t *testing.T) {
	c, st := setup(t)
	ctx := context.Background()
	other, _ := auth.New(st, false, false).CreateUser(ctx, "someone", "another-long-password")
	id, _ := st.CreateRule(ctx, store.Rule{UserID: other, InstrumentID: "US:AAPL", Pct: 1, Baseline: "prev_close", Enabled: true})
	c.do("POST", "/api/login", `{"username":"harsh","password":"correct-horse-battery"}`)
	if code, _ := c.do("DELETE", "/api/rules/"+itoa(int(id)), ""); code != 404 {
		t.Fatalf("deleting another user's rule: %d, want 404", code)
	}
	if code, _ := c.do("PUT", "/api/rules/"+itoa(int(id)), `{"pct":5,"baseline":"prev_close"}`); code != 404 {
		t.Fatalf("editing another user's rule: %d, want 404", code)
	}
}

func TestSettingsValidation(t *testing.T) {
	c, _ := setup(t)
	c.do("POST", "/api/login", `{"username":"harsh","password":"correct-horse-battery"}`)
	if code, _ := c.do("PUT", "/api/settings", `{"quiet_enabled":true,"quiet_start":"25:00","quiet_end":"07:00"}`); code != 400 {
		t.Fatalf("bad time: %d", code)
	}
	code, body := c.do("PUT", "/api/settings", `{"quiet_enabled":true,"quiet_start":"23:00","quiet_end":"07:00","push_enabled":true}`)
	if code != 200 || body["quiet_start"] != "23:00" || body["quiet_enabled"] != true {
		t.Fatalf("save: %d %v", code, body)
	}
	if code, _ := c.do("POST", "/api/push/subscribe", `{"endpoint":"http://insecure.example","keys":{"p256dh":"a","auth":"b"}}`); code != 400 {
		t.Fatalf("http push endpoint should be rejected: %d", code)
	}
	if code, _ := c.do("POST", "/api/notify/test", ""); code != 400 {
		t.Fatalf("test with no channels: %d, want 400", code)
	}
}

func TestManifestContentType(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	web := t.TempDir()
	if err := os.WriteFile(filepath.Join(web, "manifest.webmanifest"), []byte(`{"name":"x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &Server{Store: st, Auth: auth.New(st, false, false), WebDir: web}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/manifest.webmanifest")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "application/manifest+json" {
		t.Fatalf("content type %q", ct)
	}
}

func itoa(i int) string { return strconv.Itoa(i) }
