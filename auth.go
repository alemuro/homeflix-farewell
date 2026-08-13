package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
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
	base     string // plex.tv base URL; overridable in tests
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
	Thumb    string `json:"thumb"`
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

// plexFriendsResponse is the account-level users XML from plex.tv /api/users.
// Each friend carries the machineIdentifiers of the servers they can access.
type plexFriendsResponse struct {
	XMLName xml.Name `xml:"MediaContainer"`
	Users   []struct {
		ID       int    `xml:"id,attr"`
		UUID     string `xml:"uuid,attr"`
		Username string `xml:"username,attr"`
		Servers  []struct {
			MachineID string `xml:"machineIdentifier,attr"`
		} `xml:"Server"`
	} `xml:"User"`
}

func (c *plexClient) request(ctx context.Context, method, path, token string, body any) (*http.Request, error) {
	var rd *strings.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = strings.NewReader(string(b))
	} else {
		rd = strings.NewReader("")
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL()+path, rd)
	if err != nil {
		return nil, err
	}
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
	return req, nil
}

func (c *plexClient) do(ctx context.Context, method, path, token string, body any, out any) error {
	req, err := c.request(ctx, method, path, token, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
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

// doXML is like do but for plex.tv endpoints that answer XML (e.g. /api/users).
func (c *plexClient) doXML(ctx context.Context, method, path, token string, out any) error {
	req, err := c.request(ctx, method, path, token, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/xml")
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
	return xml.NewDecoder(resp.Body).Decode(out)
}

// baseURL returns the plex.tv base URL (defaulting to the real one), so
// tests can point the client at a mock server.
func (c *plexClient) baseURL() string {
	if c.base != "" {
		return c.base
	}
	return plexTvBase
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
	Thumb    string `json:"t"`
}

type auth struct {
	cfg    Config
	plex   *plexClient
	secret []byte

	mu        sync.Mutex
	homeUsers []plexUser
	homeAt    time.Time
	homeErrAt time.Time

	friends     []plexUser
	friendsAt   time.Time
	friendErrAt time.Time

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

// plexAuthEnabled reports whether login with Plex is required. With AUTH=none
// (default) the board is public and no Plex session is checked.
func (a *auth) plexAuthEnabled() bool {
	return a.cfg.AuthMode == "plex"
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

// serverMachineID resolves the owned Plex server identifier (config override
// or via Maintainerr), used to filter which friends can access our server.
func (a *auth) serverMachineID(ctx context.Context) (string, error) {
	if a.cfg.maintainerr != nil {
		return a.cfg.maintainerr.plexMachineID(ctx)
	}
	if a.cfg.PlexMachineID != "" {
		return a.cfg.PlexMachineID, nil
	}
	return "", errors.New("no Plex machine id available")
}

// friendsList returns the owner's plex.tv friends (users with shared
// libraries) that can access our server, cached for homeUsersTTL with
// stale-while-revalidate. plex.tv /api/v2/friends is deprecated (410), so we
// use the account-level /api/users XML, the same data Overseerr consumes.
// If the server machine id cannot be resolved, every account friend is
// allowed (degraded but permissive).
func (a *auth) friendsList(ctx context.Context) ([]plexUser, error) {
	a.mu.Lock()
	have := !a.friendsAt.IsZero()
	fresh := have && time.Since(a.friendsAt) < homeUsersTTL
	recentFail := !a.friendErrAt.IsZero() && time.Since(a.friendErrAt) < homeRetryWait
	friends := a.friends
	a.mu.Unlock()
	if fresh || (have && recentFail) {
		return friends, nil
	}
	owner, err := a.ownerTokenValue(ctx)
	if err != nil {
		a.markFriendErr()
		if have {
			return friends, nil
		}
		return nil, err
	}
	var resp plexFriendsResponse
	if err := a.plex.doXML(ctx, http.MethodGet, "/api/users", owner, &resp); err != nil {
		a.markFriendErr()
		if have {
			return friends, nil
		}
		return nil, err
	}
	allowed := make([]plexUser, 0, len(resp.Users))
	mid, midErr := a.serverMachineID(ctx)
	for _, u := range resp.Users {
		if midErr != nil || mid == "" {
			allowed = append(allowed, plexUser{ID: u.ID, UUID: u.UUID, Username: u.Username})
			continue
		}
		for _, s := range u.Servers {
			if s.MachineID == mid {
				allowed = append(allowed, plexUser{ID: u.ID, UUID: u.UUID, Username: u.Username})
				break
			}
		}
	}
	a.mu.Lock()
	a.friends = allowed
	a.friendsAt = time.Now()
	a.friendErrAt = time.Time{}
	friends = allowed
	a.mu.Unlock()
	return friends, nil
}

func (a *auth) markFriendErr() {
	a.mu.Lock()
	a.friendErrAt = time.Now()
	a.mu.Unlock()
}

// isAllowed reports whether the user belongs to the owner's Plex home OR is a
// friend with access to our server (shared libraries).
func (a *auth) isAllowed(ctx context.Context, username, uuid string) (bool, error) {
	inList := func(users []plexUser) bool {
		for _, u := range users {
			if strings.EqualFold(u.Username, username) || (uuid != "" && u.UUID == uuid) {
				return true
			}
		}
		return false
	}
	home, herr := a.homeUsersList(ctx)
	friends, ferr := a.friendsList(ctx)
	if herr != nil && ferr != nil {
		return false, herr
	}
	if herr == nil && inList(home) {
		return true, nil
	}
	if ferr == nil && inList(friends) {
		return true, nil
	}
	return false, nil
}

// --- handlers ---

func (a *auth) handleMe(w http.ResponseWriter, r *http.Request) {
	if !a.plexAuthEnabled() {
		writeJSON(w, http.StatusOK, map[string]any{"auth": "none", "loggedIn": false})
		return
	}
	s, err := a.currentSession(r)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"auth": "plex", "loggedIn": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"auth": "plex", "loggedIn": true, "username": s.Username, "avatar": s.Thumb})
}

// startAuth creates a Plex PIN, stores a pending state and builds the
// authorization URL. Shared by the JSON and redirect entry points.
func (a *auth) startAuth(ctx context.Context) (state, authURL string, err error) {
	p, err := a.plex.createPin(ctx)
	if err != nil {
		return "", "", err
	}
	state, err = randomToken(16)
	if err != nil {
		return "", "", err
	}
	a.pinsMu.Lock()
	a.pins[state] = pendingPin{pinID: p.ID, created: time.Now()}
	a.pinsMu.Unlock()

	authURL = fmt.Sprintf("%s#?clientID=%s&code=%s&context[device][product]=%s&context[device][device]=Web",
		plexAuthURL, a.plex.clientID, p.Code, "Homeflix%20Farewell")
	return state, authURL, nil
}

// handleLogin redirects to the app root: the login UI lives on the main
// page (popup flow), there is no separate login screen anymore.
func (a *auth) handleLogin(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// handleLoginStart returns the state + Plex authorization URL as JSON so
// the frontend can open the Plex auth page in a popup (Seerr-style) while
// polling /login/status from the page that stays open.
func (a *auth) handleLoginStart(w http.ResponseWriter, r *http.Request) {
	state, authURL, err := a.startAuth(r.Context())
	if err != nil {
		http.Error(w, "no es pot iniciar el login amb Plex: "+err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"state": state, "authUrl": authURL})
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
	s := session{Username: acct.Username, ID: acct.ID, Exp: time.Now().Add(sessionTTL).Unix(), Thumb: acct.Thumb}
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
		if !a.plexAuthEnabled() {
			next(w, r)
			return
		}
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
