package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Plex OAuth (PIN flow) — the same flow used by Seerr/Overseerr/Tautulli.
// Steps:
//  1. POST https://plex.tv/api/v2/pins?strong=true  (X-Plex-Client-Identifier) -> {id, code}
//  2. Redirect the browser to https://app.plex.tv/auth#?clientID=...&code=...
//  3. Poll GET /api/v2/pins/{id} until `authToken` appears
//  4. GET /api/v2/user with the authToken -> username/id
//  5. Allow only users present in the owner's Plex home (GET /api/v2/home/users)

const (
	plexTvBase  = "https://plex.tv"
	plexAuthURL = "https://app.plex.tv/auth"

	sessionCookie = "fw_session"
	sessionTTL    = 30 * 24 * time.Hour
	pinTTL        = 5 * time.Minute
	homeUsersTTL  = time.Hour
	homeRetryWait = 5 * time.Minute
)

type plexClient struct {
	http     *http.Client
	clientID string
	product  string
	version  string
}

type plexPin struct {
	ID        int    `json:"id"`
	Code      string `json:"code"`
	AuthToken string `json:"authToken"`
}

type plexAccount struct {
	ID       int    `json:"id"`
	UUID     string `json:"uuid"`
	Username string `json:"username"`
}

type homeUsersResponse struct {
	Users []plexUser `json:"users"`
}

type plexUser struct {
	ID       int    `json:"id"`
	UUID     string `json:"uuid"`
	Username string `json:"username"`
	Admin    bool   `json:"admin"`
	Guest    bool   `json:"guest"`
}

func (c *plexClient) do(ctx context.Context, method, path, token string, body any, out any) error {
	var rd *strings.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = strings.NewReader(string(b))
	} else {
		rd = strings.NewReader("")
	}
	req, err := http.NewRequestWithContext(ctx, method, plexTvBase+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Plex-Client-Identifier", c.clientID)
	req.Header.Set("X-Plex-Product", c.product)
	req.Header.Set("X-Plex-Version", c.version)
	req.Header.Set("X-Plex-Device", "Web")
	if token != "" {
		req.Header.Set("X-Plex-Token", token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("plex %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("plex %s: status %d", path, resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *plexClient) createPin(ctx context.Context) (*plexPin, error) {
	// IMPORTANT: the X-Plex-Product header (sent by c.do on every request)
	// is what the Plex authorization screen displays as the app name
	// ("{source} would like to sign in to your Plex account"). If this
	// header is missing when the PIN is created, pins/info returns
	// source "0" and Plex shows a generic name. There is no public app
	// registration API — this header IS the registration.
	var p plexPin
	if err := c.do(ctx, http.MethodPost, "/api/v2/pins?strong=true", "", nil, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func (c *plexClient) pollPin(ctx context.Context, id int) (*plexPin, error) {
	var p plexPin
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/api/v2/pins/%d", id), "", nil, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func (c *plexClient) account(ctx context.Context, token string) (*plexAccount, error) {
	var a plexAccount
	if err := c.do(ctx, http.MethodGet, "/api/v2/user", token, nil, &a); err != nil {
		return nil, err
	}
	return &a, nil
}

// --- sessions (stateless, HMAC-signed cookie) ---

type session struct {
	Username string `json:"u"`
	ID       int    `json:"i"`
	Exp      int64  `json:"e"`
}

type auth struct {
	cfg    Config
	plex   *plexClient
	secret []byte

	mu        sync.Mutex
	homeUsers []plexUser
	homeAt    time.Time
	homeErrAt time.Time

	pinsMu sync.Mutex
	pins   map[string]pendingPin
}

type pendingPin struct {
	pinID   int
	created time.Time
}

func newAuth(cfg Config, secret []byte) *auth {
	return &auth{
		cfg:    cfg,
		plex:   &plexClient{http: &http.Client{Timeout: 15 * time.Second}, clientID: cfg.PlexOAuthClientID, product: "Homeflix Farewell", version: "0.2.0"},
		secret: secret,
		pins:   map[string]pendingPin{},
	}
}

func (a *auth) signSession(s session) (string, error) {
	payload, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, a.secret)
	mac.Write(payload)
	sig := mac.Sum(nil)
	return base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

func (a *auth) verifySession(value string) (*session, error) {
	parts := strings.SplitN(value, ".", 2)
	if len(parts) != 2 {
		return nil, errors.New("malformed session cookie")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, err
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, a.secret)
	mac.Write(payload)
	if !hmac.Equal(mac.Sum(nil), sig) {
		return nil, errors.New("invalid session signature")
	}
	var s session
	if err := json.Unmarshal(payload, &s); err != nil {
		return nil, err
	}
	if s.Exp < time.Now().Unix() {
		return nil, errors.New("session expired")
	}
	return &s, nil
}

func (a *auth) setSessionCookie(w http.ResponseWriter, s session) error {
	val, err := a.signSession(s)
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    val,
		Path:     "/",
		HttpOnly: true,
		Secure:   a.cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(sessionTTL.Seconds()),
	})
	return nil
}

func (a *auth) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   a.cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

// ownerTokenValue returns the Plex owner token (override or resolved via Maintainerr).
func (a *auth) ownerTokenValue(ctx context.Context) (string, error) {
	if a.cfg.PlexOwnerToken != "" {
		return a.cfg.PlexOwnerToken, nil
	}
	return a.cfg.maintainerr.plexOwnerToken(ctx)
}

// homeUsersList returns the owner's Plex home users, cached for homeUsersTTL.
// On refresh failure it keeps the last known list (stale-while-revalidate)
// and backs off homeRetryWait before retrying.
func (a *auth) homeUsersList(ctx context.Context) ([]plexUser, error) {
	a.mu.Lock()
	have := len(a.homeUsers) > 0
	fresh := have && time.Since(a.homeAt) < homeUsersTTL
	recentFail := !a.homeErrAt.IsZero() && time.Since(a.homeErrAt) < homeRetryWait
	users := a.homeUsers
	a.mu.Unlock()
	if fresh || (have && recentFail) {
		return users, nil
	}
	owner, err := a.ownerTokenValue(ctx)
	if err != nil {
		a.markHomeErr()
		if have {
			return users, nil
		}
		return nil, err
	}
	var resp homeUsersResponse
	if err := a.plex.do(ctx, http.MethodGet, "/api/v2/home/users", owner, nil, &resp); err != nil {
		a.markHomeErr()
		if have {
			return users, nil
		}
		return nil, err
	}
	a.mu.Lock()
	a.homeUsers = resp.Users
	a.homeAt = time.Now()
	a.homeErrAt = time.Time{}
	users = resp.Users
	a.mu.Unlock()
	return users, nil
}

func (a *auth) markHomeErr() {
	a.mu.Lock()
	a.homeErrAt = time.Now()
	a.mu.Unlock()
}

func (a *auth) isAllowed(ctx context.Context, username, uuid string) (bool, error) {
	users, err := a.homeUsersList(ctx)
	if err != nil {
		return false, err
	}
	for _, u := range users {
		if strings.EqualFold(u.Username, username) || (uuid != "" && u.UUID == uuid) {
			return true, nil
		}
	}
	return false, nil
}

// --- handlers ---

func (a *auth) handleMe(w http.ResponseWriter, r *http.Request) {
	s, err := a.currentSession(r)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"loggedIn": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"loggedIn": true, "username": s.Username})
}

func (a *auth) handleLogin(w http.ResponseWriter, r *http.Request) {
	p, err := a.plex.createPin(r.Context())
	if err != nil {
		http.Error(w, "no es pot iniciar el login amb Plex: "+err.Error(), http.StatusBadGateway)
		return
	}
	state, err := randomToken(16)
	if err != nil {
		http.Error(w, "error intern", http.StatusInternalServerError)
		return
	}
	a.pinsMu.Lock()
	a.pins[state] = pendingPin{pinID: p.ID, created: time.Now()}
	a.pinsMu.Unlock()

	authURL := fmt.Sprintf("%s#?clientID=%s&code=%s&context[device][product]=%s&context[device][device]=Web",
		plexAuthURL, a.plex.clientID, p.Code, "Homeflix%20Farewell")

	page := strings.ReplaceAll(loginPage, "{{STATE}}", state)
	page = strings.ReplaceAll(page, "{{AUTH_URL}}", authURL)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(page))
}

func (a *auth) handleLoginStatus(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	if state == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"status": "error"})
		return
	}
	a.pinsMu.Lock()
	pp, ok := a.pins[state]
	expired := ok && time.Since(pp.created) > pinTTL
	if ok && expired {
		delete(a.pins, state)
	}
	a.pinsMu.Unlock()
	if !ok {
		writeJSON(w, http.StatusOK, map[string]string{"status": "expired"})
		return
	}
	if expired {
		writeJSON(w, http.StatusOK, map[string]string{"status": "expired"})
		return
	}

	p, err := a.plex.pollPin(r.Context(), pp.pinID)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"status": "error"})
		return
	}
	if p.AuthToken == "" {
		writeJSON(w, http.StatusOK, map[string]string{"status": "pending"})
		return
	}

	// Completed: identify the user and check access.
	acct, err := a.plex.account(r.Context(), p.AuthToken)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"status": "error"})
		return
	}
	allowed, err := a.isAllowed(r.Context(), acct.Username, acct.UUID)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"status": "error"})
		return
	}
	if !allowed {
		writeJSON(w, http.StatusOK, map[string]string{"status": "denied", "username": acct.Username})
		return
	}
	s := session{Username: acct.Username, ID: acct.ID, Exp: time.Now().Add(sessionTTL).Unix()}
	if err := a.setSessionCookie(w, s); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"status": "error"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "username": acct.Username})
}

func (a *auth) handleLogout(w http.ResponseWriter, r *http.Request) {
	a.clearSessionCookie(w)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// currentSession validates the cookie and re-checks the user is still
// allowed (using the cached home list, so a removed user is locked out
// within homeUsersTTL at most).
func (a *auth) currentSession(r *http.Request) (*session, error) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil, err
	}
	s, err := a.verifySession(c.Value)
	if err != nil {
		return nil, err
	}
	allowed, err := a.isAllowed(r.Context(), s.Username, "")
	if err != nil {
		// Degraded: plex.tv unreachable and no cached list; fall back to
		// trusting the signed session rather than locking everyone out.
		return s, nil
	}
	if !allowed {
		return nil, errors.New("user no longer allowed")
	}
	return s, nil
}

func (a *auth) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, err := a.currentSession(r); err != nil {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
				return
			}
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// loginPage is served at GET /login; it redirects to Plex and polls
// /login/status until the server completes the session.
var loginPage = `<!DOCTYPE html>
<html lang="ca">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Accedeix · Comiat</title>
<link rel="icon" href="data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 64 64'%3E%3Crect width='64' height='64' rx='14' fill='%2315120d'/%3E%3Ccircle cx='32' cy='32' r='16' fill='none' stroke='%23e8b45a' stroke-width='3'/%3E%3Cpath d='M25 40V24l14 8z' fill='%23e8b45a'/%3E%3C/svg%3E">
<link rel="preconnect" href="https://fonts.googleapis.com">
<link rel="preconnect" href="https://fonts.gstatic.com" crossorigin>
<link href="https://fonts.googleapis.com/css2?family=Archivo:wght@400;500;600&family=Fraunces:ital,opsz,wght@0,9..144,500;0,9..144,600;1,9..144,400&display=swap" rel="stylesheet">
<style>
* { box-sizing: border-box; margin: 0; padding: 0; }
body {
  background: #12100b; color: #f0e9db; font-family: "Archivo", sans-serif;
  min-height: 100vh; display: grid; place-items: center; padding: 24px;
}
.card { text-align: center; max-width: 420px; animation: rise .7s cubic-bezier(.22,1,.36,1) both; }
.eyebrow { font-size: 11px; letter-spacing: .42em; text-transform: uppercase; color: #e8b45a; }
h1 { font-family: "Fraunces", serif; font-weight: 600; font-size: clamp(48px, 12vw, 84px); margin: 14px 0 6px; }
.sub { color: #b7ac97; font-size: 15px; line-height: 1.6; }
.plex-btn {
  display: inline-flex; align-items: center; gap: 10px; margin-top: 28px;
  background: #e8b45a; color: #17130b; font: 600 13px/1 "Archivo", sans-serif;
  letter-spacing: .12em; text-transform: uppercase; border: 0; border-radius: 999px;
  padding: 14px 26px; cursor: pointer; text-decoration: none;
  transition: background .2s ease, transform .2s ease;
}
.plex-btn:hover { background: #f2c87c; transform: translateY(-2px); }
.plex-btn svg { width: 18px; height: 18px; }
.spinner {
  width: 26px; height: 26px; margin: 30px auto 12px; border-radius: 50%;
  border: 3px solid rgba(232,180,90,.25); border-top-color: #e8b45a;
  animation: spin .8s linear infinite;
}
.status { color: #7d735f; font-size: 13px; margin-top: 10px; min-height: 20px; }
.status.err { color: #e0704f; }
@keyframes spin { to { transform: rotate(360deg); } }
@keyframes rise { from { opacity: 0; transform: translateY(14px); } to { opacity: 1; transform: none; } }
.hidden { display: none; }
</style>
</head>
<body>
<div class="card">
  <p class="eyebrow">homeflix · accés</p>
  <h1>Comiat</h1>
  <p class="sub">Entra amb el teu compte de Plex per veure què desapareix de la biblioteca.</p>
  <a class="plex-btn" href="{{AUTH_URL}}">
    <svg viewBox="0 0 24 24" fill="currentColor"><path d="M12 2C6.5 2 2 6.5 2 12s4.5 10 10 10 10-4.5 10-10S17.5 2 12 2zm5.4 10.3l-6.2 3.6c-.6.4-1.4 0-1.4-.7V8.8c0-.7.8-1.1 1.4-.7l6.2 3.6c.5.4.5 1.2 0 1.6z"/></svg>
    Continua amb Plex
  </a>
  <div class="spinner hidden" id="spinner"></div>
  <p class="status" id="status"></p>
</div>
<script>
const state = "{{STATE}}";
const authUrl = "{{AUTH_URL}}";
const statusEl = document.getElementById("status");
const spinner = document.getElementById("spinner");
// If the URL already carries the # token from Plex's return, start polling immediately.
function start() {
  spinner.classList.remove("hidden");
  statusEl.textContent = "Esperant l'autorització a Plex...";
  const timer = setInterval(async () => {
    try {
      const res = await fetch("/login/status?state=" + encodeURIComponent(state), { cache: "no-store" });
      const data = await res.json();
      if (data.status === "ok") { clearInterval(timer); location.href = "/"; }
      else if (data.status === "denied") {
        clearInterval(timer); spinner.classList.add("hidden");
        statusEl.textContent = "El teu usuari de Plex no té accés a aquesta biblioteca.";
        statusEl.classList.add("err");
      } else if (data.status === "expired") {
        clearInterval(timer); spinner.classList.add("hidden");
        statusEl.textContent = "La petició ha caducat. Torna-ho a provar.";
        statusEl.classList.add("err");
      } else if (data.status === "error") {
        clearInterval(timer); spinner.classList.add("hidden");
        statusEl.textContent = "Error en connectar amb Plex. Torna-ho a provar.";
        statusEl.classList.add("err");
      }
    } catch (e) { /* keep polling */ }
  }, 2000);
}
window.addEventListener("load", start);
</script>
</body>
</html>`
