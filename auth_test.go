package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testAuth(t *testing.T) *auth {
	t.Helper()
	cfg := Config{
		MaintainerrURL:    "https://maintainerr.immaleix.casa",
		PlexBaseURL:       "https://plex.immaleix.casa",
		PlexOAuthClientID: "homeflix-farewell",
		AuthMode:          "plex",
		CookieSecure:      false,
		HTTPTimeout:       15 * time.Second,
	}
	a := newAuth(cfg, []byte("test-secret-123"))
	// Seed the home-users and friends caches so unit tests need no network.
	a.homeUsers = []plexUser{{ID: 4402932, UUID: "afcf3bc3a7bd098a", Username: "alemuro", Admin: true}}
	a.homeAt = time.Now()
	a.friendsAt = time.Now() // empty friends list, cached
	return a
}

func TestSessionSignVerify(t *testing.T) {
	a := testAuth(t)
	s := session{Username: "alemuro", ID: 4402932, Exp: time.Now().Add(time.Hour).Unix()}
	val, err := a.signSession(s)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	got, err := a.verifySession(val)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if got.Username != "alemuro" || got.ID != 4402932 {
		t.Fatalf("wrong session: %+v", got)
	}
	if _, err := a.verifySession(val[:len(val)-2] + "xx"); err == nil {
		t.Fatal("tampered cookie accepted")
	}
	if _, err := a.verifySession("abc.def"); err == nil {
		t.Fatal("garbage cookie accepted")
	}
	exp := session{Username: "alemuro", ID: 1, Exp: time.Now().Add(-time.Hour).Unix()}
	expVal, _ := a.signSession(exp)
	if _, err := a.verifySession(expVal); err == nil {
		t.Fatal("expired cookie accepted")
	}
}

func TestRequireAuth(t *testing.T) {
	a := testAuth(t)
	h := a.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	// No cookie -> 401 for /api/*.
	req := httptest.NewRequest(http.MethodGet, "/api/farewell", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no cookie: got %d, want 401", rec.Code)
	}

	// Valid cookie for an allowed user -> 204.
	s := session{Username: "alemuro", ID: 4402932, Exp: time.Now().Add(time.Hour).Unix()}
	val, _ := a.signSession(s)
	req = httptest.NewRequest(http.MethodGet, "/api/farewell", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: val})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("allowed user: got %d, want 204", rec.Code)
	}

	// Valid signature but user NOT in home list -> 401.
	s2 := session{Username: "intrus", ID: 999, Exp: time.Now().Add(time.Hour).Unix()}
	val2, _ := a.signSession(s2)
	req = httptest.NewRequest(http.MethodGet, "/api/farewell", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: val2})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("disallowed user: got %d, want 401", rec.Code)
	}

	// Non-/api path without cookie -> redirect to /login.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("non-api redirect: got %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestHandleMe(t *testing.T) {
	a := testAuth(t)
	// Logged out.
	req := httptest.NewRequest(http.MethodGet, "/me", nil)
	rec := httptest.NewRecorder()
	a.handleMe(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("logged out: got %d, want 401", rec.Code)
	}
	// Logged in (with avatar).
	s := session{Username: "alemuro", ID: 4402932, Exp: time.Now().Add(time.Hour).Unix(), Thumb: "https://plex.tv/api/users/4402932/avatar"}
	val, _ := a.signSession(s)
	req = httptest.NewRequest(http.MethodGet, "/me", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: val})
	rec = httptest.NewRecorder()
	a.handleMe(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "alemuro") ||
		!strings.Contains(rec.Body.String(), `"avatar":"https://plex.tv/api/users/4402932/avatar"`) {
		t.Fatalf("logged in: got %d %s", rec.Code, rec.Body.String())
	}
}

func TestAuthNoneMode(t *testing.T) {
	cfg := Config{AuthMode: "none"}
	a := newAuth(cfg, []byte("test-secret-123"))

	// requireAuth passes through without any cookie (public board).
	h := a.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	req := httptest.NewRequest(http.MethodGet, "/api/farewell", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("none mode: got %d, want 204", rec.Code)
	}

	// /me reports the mode without requiring a session.
	req = httptest.NewRequest(http.MethodGet, "/me", nil)
	rec = httptest.NewRecorder()
	a.handleMe(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("none mode /me: got %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"auth":"none"`) {
		t.Fatalf("none mode /me: unexpected body %s", rec.Body.String())
	}
}

func TestLogoutClearsCookie(t *testing.T) {
	a := testAuth(t)
	req := httptest.NewRequest(http.MethodPost, "/logout", nil)
	rec := httptest.NewRecorder()
	a.handleLogout(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("logout: got %d", rec.Code)
	}
	c := rec.Result().Cookies()
	if len(c) != 1 || c[0].MaxAge != -1 {
		t.Fatalf("logout should clear the cookie, got %+v", c)
	}
}

// TestLoginFlowPending exercises the real PIN flow up to the point where a
// human must approve: /login/start creates a pin on plex.tv and returns the
// state + auth URL; /login/status then reports "pending" (needs network).
func TestLoginFlowPending(t *testing.T) {
	a := testAuth(t)

	// /login now just redirects to the app root (no standalone login page).
	req := httptest.NewRequest(http.MethodGet, "/login", nil)
	rec := httptest.NewRecorder()
	a.handleLogin(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("login redirect: got %d %q", rec.Code, rec.Header().Get("Location"))
	}

	// /login/start returns JSON with state + authUrl.
	req = httptest.NewRequest(http.MethodGet, "/login/start", nil)
	rec = httptest.NewRecorder()
	a.handleLoginStart(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login/start: got %d (%s)", rec.Code, rec.Body.String())
	}
	var start struct {
		State   string `json:"state"`
		AuthURL string `json:"authUrl"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &start); err != nil {
		t.Fatalf("login/start json: %v (%s)", err, rec.Body.String())
	}
	if len(start.State) != 32 {
		t.Fatalf("unexpected state: %q", start.State)
	}
	if !strings.Contains(start.AuthURL, "app.plex.tv/auth") || !strings.Contains(start.AuthURL, "homeflix-farewell") {
		t.Fatalf("auth url malformed: %q", start.AuthURL)
	}
	req2 := httptest.NewRequest(http.MethodGet, "/login/status?state="+start.State, nil)
	rec2 := httptest.NewRecorder()
	a.handleLoginStatus(rec2, req2)
	if !strings.Contains(rec2.Body.String(), `"status":"pending"`) &&
		!strings.Contains(rec2.Body.String(), `"status":"ok"`) &&
		!strings.Contains(rec2.Body.String(), `"status":"error"`) {
		t.Fatalf("unexpected status: %s", rec2.Body.String())
	}
}

// TestLoginFlowComplete exercises the whole PIN flow against a mock plex.tv:
// /login/start creates a pin, /login/status completes it (user approved),
// the session cookie carries the Plex thumb, and /me returns it as avatar.
func TestLoginFlowComplete(t *testing.T) {
	var sawUserToken, sawHomeToken, sawFriendsToken string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/pins", func(w http.ResponseWriter, r *http.Request) {
		// createPin: POST /api/v2/pins?strong=true -> pin without authToken.
		writeJSON(w, http.StatusCreated, plexPin{ID: 123, Code: "CODE123"})
	})
	mux.HandleFunc("/api/v2/pins/", func(w http.ResponseWriter, r *http.Request) {
		// pollPin: GET /api/v2/pins/{id} -> approved pin with authToken.
		writeJSON(w, http.StatusOK, plexPin{ID: 123, Code: "CODE123", AuthToken: "PLEXTOKEN"})
	})
	mux.HandleFunc("/api/v2/user", func(w http.ResponseWriter, r *http.Request) {
		sawUserToken = r.Header.Get("X-Plex-Token")
		// The login user is a friend (NOT in the Plex home).
		writeJSON(w, http.StatusOK, plexAccount{ID: 549930873, UUID: "u-friend", Username: "cristinacastanyer", Thumb: "https://plex.tv/api/users/549930873/avatar"})
	})
	mux.HandleFunc("/api/v2/home/users", func(w http.ResponseWriter, r *http.Request) {
		sawHomeToken = r.Header.Get("X-Plex-Token")
		// Only the owner is in the Plex home; the login user is a friend.
		writeJSON(w, http.StatusOK, homeUsersResponse{Users: []plexUser{{ID: 4402932, UUID: "u-owner", Username: "alemuro", Admin: true}}})
	})
	mux.HandleFunc("/api/users", func(w http.ResponseWriter, r *http.Request) {
		sawFriendsToken = r.Header.Get("X-Plex-Token")
		// Friends XML (plex.tv /api/users): friend1 has access to our server.
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<MediaContainer>
  <User id="549930873" username="cristinacastanyer">
    <Server machineIdentifier="MACHINE-1"/>
  </User>
  <User id="999" username="otheruser">
    <Server machineIdentifier="OTHER-MACHINE"/>
  </User>
</MediaContainer>`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	cfg := Config{AuthMode: "plex", PlexOwnerToken: "OWNERTOKEN", PlexMachineID: "MACHINE-1", CookieSecure: false}
	a := newAuth(cfg, []byte("test-secret-123"))
	a.plex.base = srv.URL

	// 1. Start: creates the pin and returns state + auth URL.
	req := httptest.NewRequest(http.MethodGet, "/login/start", nil)
	rec := httptest.NewRecorder()
	a.handleLoginStart(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login/start: got %d (%s)", rec.Code, rec.Body.String())
	}
	var start struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &start); err != nil || start.State == "" {
		t.Fatalf("login/start: bad json %v (%s)", err, rec.Body.String())
	}

	// 2. Status: pin approved -> session cookie set with username.
	req = httptest.NewRequest(http.MethodGet, "/login/status?state="+start.State, nil)
	rec = httptest.NewRecorder()
	a.handleLoginStatus(rec, req)
	if !strings.Contains(rec.Body.String(), `"status":"ok"`) {
		t.Fatalf("login/status: got %s", rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("login/status: expected session cookie, got %+v", cookies)
	}

	// 3. /me with the session cookie returns username + avatar.
	req = httptest.NewRequest(http.MethodGet, "/me", nil)
	req.AddCookie(cookies[0])
	rec = httptest.NewRecorder()
	a.handleMe(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/me: got %d (%s)", rec.Code, rec.Body.String())
	}
	for _, want := range []string{`"username":"cristinacastanyer"`, `"avatar":"https://plex.tv/api/users/549930873/avatar"`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("/me: missing %s in %s", want, rec.Body.String())
		}
	}

	// 4. Sanity: the right tokens were used on plex.tv.
	if sawUserToken != "PLEXTOKEN" {
		t.Fatalf("account call used token %q, want PLEXTOKEN", sawUserToken)
	}
	if sawHomeToken != "OWNERTOKEN" {
		t.Fatalf("home users call used token %q, want OWNERTOKEN", sawHomeToken)
	}
	if sawFriendsToken != "OWNERTOKEN" {
		t.Fatalf("friends call used token %q, want OWNERTOKEN", sawFriendsToken)
	}
}

// TestIsAllowedReal checks access control against the REAL Plex home list,
// resolving the owner token from Maintainerr (needs network).
func TestIsAllowedReal(t *testing.T) {
	cfg := loadConfig()
	client := newMaintainerrClient(cfg)
	cfg.maintainerr = client
	a := newAuth(cfg, []byte("test-secret-123"))
	ctx := context.Background()

	ok, err := a.isAllowed(ctx, "alemuro", "")
	if err != nil {
		t.Fatalf("isAllowed alemuro: %v", err)
	}
	if !ok {
		t.Fatal("alemuro should be allowed (owner)")
	}
	ok, err = a.isAllowed(ctx, "no-such-user-xyz", "")
	if err != nil {
		t.Fatalf("isAllowed unknown: %v", err)
	}
	if ok {
		t.Fatal("unknown user should NOT be allowed")
	}
}
