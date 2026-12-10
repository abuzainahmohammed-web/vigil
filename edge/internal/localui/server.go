// Package localui serves the edge's on-prem console and its LAN API. It works with no
// internet: technicians open http://<edge-ip>:8080 on site.
//
// Sign-in: the console password is created the first time the console is opened on the
// edge PC itself (from another computer, setup is refused until then). Scripts can use
// "Authorization: Bearer <localToken>" from the edge configuration instead.
package localui

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pixora/vigil/edge/internal/engine"
)

// Backend is what the console can see and do.
type Backend interface {
	Status() map[string]any
	Drivers() any
	Scan(subnets []string) error
	AddDevice(engine.DeviceConfig) error
	UpdateDevice(engine.DeviceConfig) error
	RemoveDevice(id string) error
	TestDevice(engine.DeviceConfig) (any, error)
	Command(id, action string, args map[string]any) error
	Pair(url, code string) (any, error)
	Unpair() error
	AddController(id, ip string) (map[string]any, error)
	RemoveController(id string) error
	SetControllerDial(id string, port int) error
	Settings() map[string]any
	SaveSettings(map[string]any) error
	Logs(n int) []string
	LocalToken() string
	PasswordHash() string
	SetPasswordHash(string) error
}

// Server wires the HTTP handlers.
type Server struct {
	Backend Backend

	mu       sync.Mutex
	sessions map[string]time.Time
	fails    map[string][]time.Time
}

//go:embed console.html
var consoleHTML []byte

// Shared with the cloud dashboard (copied from platform/web by scripts/sync-shared.sh).
//
//go:embed devices.js
var devicesJS []byte

//go:embed icon.svg
var iconSVG []byte

const cookieName = "vigil_edge"

// Handler returns the HTTP mux.
func (s *Server) Handler() http.Handler {
	s.sessions, s.fails = map[string]time.Time{}, map[string][]time.Time{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.page)
	mux.HandleFunc("GET /devices.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Write(devicesJS)
	})
	mux.HandleFunc("GET /icon.svg", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Write(iconSVG)
	})
	mux.HandleFunc("GET /api/session", s.session)
	mux.HandleFunc("POST /api/setup", s.setup)
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", s.logout)

	a := func(h func(http.ResponseWriter, *http.Request) (any, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !s.authed(r) {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
				return
			}
			// Browsers cannot send this header cross-site without CORS permission: blocks CSRF.
			if r.Method != http.MethodGet && r.Header.Get("X-Vigil") == "" && !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "missing X-Vigil header"})
				return
			}
			v, err := h(w, r)
			if err != nil {
				code := http.StatusBadRequest
				if errors.Is(err, engine.ErrNoDevice) {
					code = http.StatusNotFound
				}
				writeJSON(w, code, map[string]any{"error": err.Error(), "result": v})
				return
			}
			if v == nil {
				v = map[string]bool{"ok": true}
			}
			writeJSON(w, http.StatusOK, v)
		}
	}
	mux.HandleFunc("GET /api/status", a(func(w http.ResponseWriter, r *http.Request) (any, error) { return s.Backend.Status(), nil }))
	mux.HandleFunc("GET /api/drivers", a(func(w http.ResponseWriter, r *http.Request) (any, error) { return s.Backend.Drivers(), nil }))
	mux.HandleFunc("GET /api/logs", a(func(w http.ResponseWriter, r *http.Request) (any, error) {
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		return s.Backend.Logs(n), nil
	}))
	mux.HandleFunc("POST /api/scan", a(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct{ Subnets string }
		decode(r, &b)
		return nil, s.Backend.Scan(strings.FieldsFunc(b.Subnets, func(c rune) bool { return c == ',' || c == ' ' }))
	}))
	mux.HandleFunc("POST /api/devices", a(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var dc engine.DeviceConfig
		if err := decode(r, &dc); err != nil {
			return nil, err
		}
		return nil, s.Backend.AddDevice(dc)
	}))
	mux.HandleFunc("POST /api/devices/test", a(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var dc engine.DeviceConfig
		if err := decode(r, &dc); err != nil {
			return nil, err
		}
		return s.Backend.TestDevice(dc)
	}))
	mux.HandleFunc("PUT /api/devices/{id}", a(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var dc engine.DeviceConfig
		if err := decode(r, &dc); err != nil {
			return nil, err
		}
		dc.ID = r.PathValue("id")
		return nil, s.Backend.UpdateDevice(dc)
	}))
	mux.HandleFunc("DELETE /api/devices/{id}", a(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return nil, s.Backend.RemoveDevice(r.PathValue("id"))
	}))
	// Device commands: POST /api/command/<id> or /api/command/<agent>/<device> {"action":..., "args":{...}}
	command := a(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			Action string         `json:"action"`
			Args   map[string]any `json:"args"`
		}
		if err := decode(r, &b); err != nil || b.Action == "" {
			return nil, fmt.Errorf(`body must be {"action":..., "args":{...}}`)
		}
		id := r.PathValue("id")
		if dev := r.PathValue("dev"); dev != "" {
			id += "/" + dev
		}
		return nil, s.Backend.Command(id, b.Action, b.Args)
	})
	mux.HandleFunc("POST /api/command/{id...}", command)
	mux.HandleFunc("POST /api/devices/{id}", command)       // v0.4 paths
	mux.HandleFunc("POST /api/devices/{id}/{dev}", command) // (agent devices)
	mux.HandleFunc("POST /api/cloud/pair", a(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct{ URL, Code string }
		if err := decode(r, &b); err != nil {
			return nil, err
		}
		return s.Backend.Pair(b.URL, b.Code)
	}))
	mux.HandleFunc("POST /api/cloud/unpair", a(func(w http.ResponseWriter, r *http.Request) (any, error) { return nil, s.Backend.Unpair() }))
	mux.HandleFunc("POST /api/controllers", a(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct{ ID, IP string }
		if err := decode(r, &b); err != nil {
			return nil, err
		}
		return s.Backend.AddController(strings.TrimSpace(b.ID), strings.TrimSpace(b.IP))
	}))
	mux.HandleFunc("PUT /api/controllers/{id}/dial", a(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct{ Port int }
		if err := decode(r, &b); err != nil {
			return nil, err
		}
		return nil, s.Backend.SetControllerDial(r.PathValue("id"), b.Port)
	}))
	mux.HandleFunc("DELETE /api/controllers/{id}", a(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return nil, s.Backend.RemoveController(r.PathValue("id"))
	}))
	mux.HandleFunc("GET /api/settings", a(func(w http.ResponseWriter, r *http.Request) (any, error) { return s.Backend.Settings(), nil }))
	mux.HandleFunc("PUT /api/settings", a(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b map[string]any
		if err := decode(r, &b); err != nil {
			return nil, err
		}
		return nil, s.Backend.SaveSettings(b)
	}))
	mux.HandleFunc("POST /api/password", a(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct{ Old, New string }
		if err := decode(r, &b); err != nil {
			return nil, err
		}
		if !checkPassword(s.Backend.PasswordHash(), b.Old) {
			return nil, fmt.Errorf("the current password is not right")
		}
		if len(b.New) < 8 {
			return nil, fmt.Errorf("use at least 8 characters")
		}
		h, err := hashPassword(b.New)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		s.sessions = map[string]time.Time{} // sign out everyone else
		s.mu.Unlock()
		if err := s.Backend.SetPasswordHash(h); err != nil {
			return nil, err
		}
		s.newSession(w)
		return nil, nil
	}))
	return securityHeaders(mux)
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		h.ServeHTTP(w, r)
	})
}

func decode(r *http.Request, v any) error {
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 256<<10)).Decode(v); err != nil {
		return fmt.Errorf("invalid request body")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func (s *Server) page(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(consoleHTML)
}

// ---------- sign-in ----------

func isLocal(r *http.Request) bool {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func clientIP(r *http.Request) string {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	return host
}

func (s *Server) authed(r *http.Request) bool {
	if t := s.Backend.LocalToken(); t != "" {
		if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") && hmac.Equal([]byte(h[7:]), []byte(t)) {
			return true
		}
	}
	c, err := r.Cookie(cookieName)
	if err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.sessions[c.Value]
	if !ok || time.Now().After(exp) {
		delete(s.sessions, c.Value)
		return false
	}
	s.sessions[c.Value] = time.Now().Add(12 * time.Hour)
	return true
}

func (s *Server) newSession(w http.ResponseWriter) {
	b := make([]byte, 32)
	rand.Read(b)
	id := base64.RawURLEncoding.EncodeToString(b)
	s.mu.Lock()
	for k, exp := range s.sessions {
		if time.Now().After(exp) {
			delete(s.sessions, k)
		}
	}
	s.sessions[id] = time.Now().Add(12 * time.Hour)
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: id, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"setup": s.Backend.PasswordHash() != "", "authed": s.authed(r), "local": isLocal(r)})
}

func (s *Server) setup(w http.ResponseWriter, r *http.Request) {
	if s.Backend.PasswordHash() != "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "a password is already set"})
		return
	}
	if !isLocal(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "create the console password on the edge PC itself (open http://localhost:8080 there)"})
		return
	}
	var b struct{ Password string }
	if decode(r, &b) != nil || len(b.Password) < 8 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "use at least 8 characters"})
		return
	}
	h, err := hashPassword(b.Password)
	if err == nil {
		err = s.Backend.SetPasswordHash(h)
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.newSession(w)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	s.mu.Lock()
	var recent []time.Time
	for _, t := range s.fails[ip] {
		if time.Since(t) < 5*time.Minute {
			recent = append(recent, t)
		}
	}
	s.fails[ip] = recent
	s.mu.Unlock()
	if len(recent) >= 5 {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many attempts: wait 5 minutes"})
		return
	}
	var b struct{ Password string }
	decode(r, &b)
	if !checkPassword(s.Backend.PasswordHash(), b.Password) {
		s.mu.Lock()
		s.fails[ip] = append(s.fails[ip], time.Now())
		s.mu.Unlock()
		time.Sleep(400 * time.Millisecond)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "wrong password"})
		return
	}
	s.newSession(w)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		s.mu.Lock()
		delete(s.sessions, c.Value)
		s.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

const pbkdfIter = 210000

func hashPassword(pw string) (string, error) {
	salt := make([]byte, 16)
	rand.Read(salt)
	k, err := pbkdf2.Key(sha256.New, pw, salt, pbkdfIter, 32)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", pbkdfIter, base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(k)), nil
}

func checkPassword(stored, pw string) bool {
	p := strings.Split(stored, "$")
	if len(p) != 4 || p[0] != "pbkdf2-sha256" {
		return false
	}
	iter, _ := strconv.Atoi(p[1])
	salt, e1 := base64.RawStdEncoding.DecodeString(p[2])
	want, e2 := base64.RawStdEncoding.DecodeString(p[3])
	if e1 != nil || e2 != nil || iter < 1000 {
		return false
	}
	k, err := pbkdf2.Key(sha256.New, pw, salt, iter, len(want))
	return err == nil && hmac.Equal(k, want)
}
