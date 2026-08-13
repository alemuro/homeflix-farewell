package main

import (
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"log"
	"net/http"
	"os"
	"time"
)

//go:embed all:web
var webFS embed.FS

// Config holds runtime configuration, all overridable via environment.
type Config struct {
	MaintainerrURL    string
	MaintainerrAPIKey string
	PlexBaseURL       string
	PlexMachineID     string // optional override; resolved from Plex API when empty
	PlexOAuthClientID string
	PlexOwnerToken    string // optional override; resolved from Maintainerr when empty
	AuthMode          string // "none" (default) | "plex"
	CookieSecure      bool
	Port              string
	CacheTTL          time.Duration
	HTTPTimeout       time.Duration
	maintainerr       *maintainerrClient
}

func loadConfig() Config {
	getenv := func(key, def string) string {
		if v := os.Getenv(key); v != "" {
			return v
		}
		return def
	}
	authMode := getenv("AUTH", "none")
	if authMode != "none" && authMode != "plex" {
		log.Printf("WARNING: AUTH=%q no reconegut — es fa servir \"none\"", authMode)
		authMode = "none"
	}
	cfg := Config{
		MaintainerrURL:    getenv("MAINTAINTERR_URL", "https://maintainerr.immaleix.casa"),
		MaintainerrAPIKey: os.Getenv("MAINTAINTERR_API_KEY"),
		PlexBaseURL:       getenv("PLEX_BASE_URL", "https://plex.immaleix.casa"),
		PlexMachineID:     os.Getenv("PLEX_MACHINE_ID"),
		PlexOAuthClientID: getenv("PLEX_OAUTH_CLIENT_ID", "homeflix-farewell"),
		PlexOwnerToken:    os.Getenv("PLEX_OWNER_TOKEN"),
		AuthMode:          authMode,
		CookieSecure:      getenv("COOKIE_SECURE", "true") != "false",
		Port:              getenv("PORT", "3000"),
		CacheTTL:          60 * time.Second,
		HTTPTimeout:       60 * time.Second, // maintainerr media-content endpoints can take ~30s
	}
	if v := os.Getenv("CACHE_TTL_SECONDS"); v != "" {
		if d, err := time.ParseDuration(v + "s"); err == nil {
			cfg.CacheTTL = d
		}
	}
	if v := os.Getenv("HTTP_TIMEOUT_SECONDS"); v != "" {
		if d, err := time.ParseDuration(v + "s"); err == nil {
			cfg.HTTPTimeout = d
		}
	}
	return cfg
}

func main() {
	cfg := loadConfig()
	client := newMaintainerrClient(cfg)
	cfg.maintainerr = client
	app := &farewellApp{cfg: cfg, client: client}

	// Session secret: required for stable sessions across restarts.
	// If missing, generate one (sessions reset on restart) and warn loudly.
	secret := os.Getenv("SESSION_SECRET")
	if secret == "" {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			log.Fatalf("SESSION_SECRET missing and cannot generate: %v", err)
		}
		secret = hex.EncodeToString(b)
		log.Printf("WARNING: SESSION_SECRET no configurat — sessions no persistiran entre reinicis")
	}
	a := newAuth(cfg, []byte(secret))

	webSub, err := fs.Sub(webFS, "web")
	if err != nil {
		log.Fatalf("embed: %v", err)
	}

	mux := http.NewServeMux()
	// Public: static frontend, auth endpoints, health.
	mux.Handle("/", http.FileServer(http.FS(webSub)))
	mux.HandleFunc("/me", a.handleMe)
	mux.HandleFunc("/login", a.handleLogin)
	mux.HandleFunc("/login/start", a.handleLoginStart)
	mux.HandleFunc("/login/status", a.handleLoginStatus)
	mux.HandleFunc("/logout", a.handleLogout)
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})
	// Protected: the data.
	mux.HandleFunc("/api/farewell", a.requireAuth(app.handleFarewell))

	log.Printf("homeflix-farewell listening on :%s (maintainerr=%s, plex=%s, oauth_client=%s, auth=%s)",
		cfg.Port, cfg.MaintainerrURL, cfg.PlexBaseURL, cfg.PlexOAuthClientID, cfg.AuthMode)
	log.Fatal(http.ListenAndServe(":"+cfg.Port, mux))
}
