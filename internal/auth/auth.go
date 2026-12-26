// Package auth handles accounts and cookie sessions. There is no public
// signup; accounts are created from the command line.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"stock-alerts/internal/store"
)

const (
	CookieName  = "sa_session"
	sessionTTL  = 30 * 24 * time.Hour
	maxFailures = 10
	failWindow  = 15 * time.Minute
)

// BcryptCost is a variable only so tests can lower it.
var BcryptCost = 12

var (
	ErrInvalidLogin = errors.New("invalid username or password")
	ErrRateLimited  = errors.New("too many failed attempts, try again later")
	ErrUserExists   = errors.New("user already exists")
)

type Auth struct {
	st           *store.Store
	secureCookie bool
	trustProxy   bool
	dummyHash    []byte

	mu       sync.Mutex
	failures map[string][]time.Time
}

func New(st *store.Store, secureCookie, trustProxy bool) *Auth {
	// Comparing against a dummy hash for unknown users keeps response times
	// similar, so the login form doesn't reveal which usernames exist.
	dummy, _ := bcrypt.GenerateFromPassword([]byte("dummy-password-for-timing"), BcryptCost)
	return &Auth{st: st, secureCookie: secureCookie, trustProxy: trustProxy, dummyHash: dummy, failures: map[string][]time.Time{}}
}

func ValidateCredentials(username, password string) error {
	if len(username) < 3 || len(username) > 32 || strings.ContainsAny(username, " \t\r\n") {
		return errors.New("username must be 3-32 characters with no spaces")
	}
	if len(password) < 10 {
		return errors.New("password must be at least 10 characters")
	}
	if len(password) > 72 {
		return errors.New("password must be at most 72 bytes")
	}
	return nil
}

func (a *Auth) CreateUser(ctx context.Context, username, password string) (int64, error) {
	if err := ValidateCredentials(username, password); err != nil {
		return 0, err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), BcryptCost)
	if err != nil {
		return 0, err
	}
	res, err := a.st.DB.ExecContext(ctx, `INSERT INTO users(username, password_hash, created_at) VALUES(?, ?, ?)`,
		username, string(hash), store.Now())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return 0, ErrUserExists
		}
		return 0, err
	}
	return res.LastInsertId()
}

// SetPassword changes a password and signs the user out everywhere.
func (a *Auth) SetPassword(ctx context.Context, username, password string) error {
	if err := ValidateCredentials(username, password); err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), BcryptCost)
	if err != nil {
		return err
	}
	res, err := a.st.DB.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE username = ?`, string(hash), username)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	_, err = a.st.DB.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = (SELECT id FROM users WHERE username = ?)`, username)
	return err
}

func (a *Auth) Login(ctx context.Context, w http.ResponseWriter, r *http.Request, username, password string) error {
	keys := []string{"ip:" + a.clientIP(r), "user:" + strings.ToLower(username)}
	if a.limited(keys) {
		return ErrRateLimited
	}
	var id int64
	var hash string
	err := a.st.DB.QueryRowContext(ctx, `SELECT id, password_hash FROM users WHERE username = ?`, username).Scan(&id, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		bcrypt.CompareHashAndPassword(a.dummyHash, []byte(password))
		a.recordFailure(keys)
		return ErrInvalidLogin
	}
	if err != nil {
		return err
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		a.recordFailure(keys)
		return ErrInvalidLogin
	}
	a.clearFailures(keys)

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	expires := time.Now().Add(sessionTTL)
	if _, err := a.st.DB.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at < ?`, time.Now().UnixMilli()); err != nil {
		return err
	}
	if _, err := a.st.DB.ExecContext(ctx, `INSERT INTO sessions(token_hash, user_id, expires_at) VALUES(?, ?, ?)`,
		hashToken(token), id, expires.UnixMilli()); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name: CookieName, Value: token, Path: "/", Expires: expires,
		HttpOnly: true, Secure: a.secureCookie, SameSite: http.SameSiteLaxMode,
	})
	return nil
}

func (a *Auth) Logout(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(CookieName); err == nil {
		a.st.DB.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, hashToken(c.Value))
	}
	http.SetCookie(w, &http.Cookie{Name: CookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: a.secureCookie, SameSite: http.SameSiteLaxMode})
}

type User struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
}

func (a *Auth) UserFromRequest(r *http.Request) (User, bool) {
	c, err := r.Cookie(CookieName)
	if err != nil || c.Value == "" {
		return User{}, false
	}
	var u User
	err = a.st.DB.QueryRowContext(r.Context(), `SELECT u.id, u.username FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ? AND s.expires_at > ?`, hashToken(c.Value), time.Now().UnixMilli()).Scan(&u.ID, &u.Username)
	return u, err == nil
}

func hashToken(t string) string {
	sum := sha256.Sum256([]byte(t))
	return hex.EncodeToString(sum[:])
}

func (a *Auth) clientIP(r *http.Request) string {
	if a.trustProxy {
		// The reverse proxy appends the real client address as the last entry.
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			return strings.TrimSpace(parts[len(parts)-1])
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (a *Auth) limited(keys []string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	cutoff := time.Now().Add(-failWindow)
	for _, k := range keys {
		recent := a.failures[k][:0]
		for _, t := range a.failures[k] {
			if t.After(cutoff) {
				recent = append(recent, t)
			}
		}
		if len(recent) == 0 {
			delete(a.failures, k)
		} else {
			a.failures[k] = recent
		}
		if len(recent) >= maxFailures {
			return true
		}
	}
	return false
}

func (a *Auth) recordFailure(keys []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, k := range keys {
		a.failures[k] = append(a.failures[k], time.Now())
	}
}

func (a *Auth) clearFailures(keys []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, k := range keys {
		delete(a.failures, k)
	}
}
