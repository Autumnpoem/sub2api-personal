package main

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed index.html
var html []byte

//go:embed portal.css
var css []byte

//go:embed portal.js
var js []byte

type input struct {
	ID          int64   `json:"id"`
	Name        string  `json:"name"`
	Email       string  `json:"email"`
	Password    string  `json:"password"`
	Token       string  `json:"access_token"`
	TOTP        string  `json:"totp_code"`
	GroupID     int64   `json:"group_id"`
	Public      []int64 `json:"public_group_ids"`
	Callback    string  `json:"callback"`
	Content     string  `json:"content"`
	Schedulable *bool   `json:"schedulable"`
}
type Session struct {
	UID       int64
	JWT, Temp string
	Flow      oauthFlow
	Expires   time.Time
}
type App struct {
	store     *Store
	base, key string
	origins   []string
	secure    bool
	mu        sync.Mutex
	sessions  map[string]Session
}

func (app *App) cookie() string {
	if app.secure {
		return "__Secure-sub2_personal"
	}
	return "sub2_personal_test"
}
func (app *App) readSession(sid string) Session {
	app.mu.Lock()
	defer app.mu.Unlock()
	if s, found := app.sessions[sid]; found && time.Now().Before(s.Expires) {
		return s
	}
	delete(app.sessions, sid)
	return Session{}
}
func (app *App) forget(id int64) {
	app.mu.Lock()
	defer app.mu.Unlock()
	for k, v := range app.sessions {
		if v.UID == id {
			delete(app.sessions, k)
		}
	}
}
func (app *App) replace(w http.ResponseWriter, prior string, s Session) {
	app.mu.Lock()
	defer app.mu.Unlock()
	delete(app.sessions, prior)
	for k, other := range app.sessions {
		if time.Now().After(other.Expires) {
			delete(app.sessions, k)
		}
	}
	c := http.Cookie{Name: app.cookie(), Secure: app.secure, Path: "/self/", HttpOnly: true, SameSite: http.SameSiteStrictMode}
	if s.JWT != "" || s.Temp != "" {
		buf := make([]byte, 32)
		rand.Read(buf)
		c.Value = base64.RawURLEncoding.EncodeToString(buf)
		app.sessions[c.Value] = s
	} else {
		c.MaxAge = -1
	}
	http.SetCookie(w, &c)
}
func who(u User, m Member) obj {
	return obj{"id": u.ID, "email": u.Email, "role": u.Role, "group_id": m.GroupID}
}

// A supplied Authorization header always takes precedence over the legacy cookie.
// Validate with Sub2API itself, including a fresh role and status check.
func (app *App) identify(r *http.Request, sid string) (api, User, string, error) {
	a := api{ctx: r.Context(), base: app.base, management: app.key}
	var session Session
	headers := r.Header.Values("Authorization")
	if len(headers) > 0 {
		token, ok := strings.CutPrefix(headers[0], "Bearer ")
		if !ok || len(headers) != 1 || token == "" || strings.ContainsAny(token, " \t\r\n,") {
			return a, User{}, "", expired
		}
		a = a.asUser(token)
	} else {
		session = app.readSession(sid)
		a = a.asUser(session.JWT)
	}
	u, err := a.me()
	if err != nil {
		return a, User{}, "", err
	}
	id := strconv.FormatInt(u.ID, 10)
	if expected := r.Header.Get("X-Self-User"); expected != "" && expected != id {
		return a, User{}, "", expired
	}
	if len(headers) != 0 {
		// Bind a pending OAuth flow to the validated user across main-site token refreshes.
		sid = "main:" + id
	} else if session.UID != u.ID {
		return a, User{}, "", expired
	}
	return a, u, sid, nil
}

func (app *App) entry(r *http.Request) (any, error) {
	_, u, _, err := app.identify(r, "")
	if err != nil {
		return nil, err
	}
	if u.Role != "admin" && !app.store.get(u.ID).permits(u) {
		return nil, denied
	}
	return obj{"role": u.Role}, nil
}

func (app *App) login(w http.ResponseWriter, a api, sid, action string, in input) (any, error) {
	var res struct {
		Token string `json:"access_token"`
		Temp  string `json:"temp_token"`
		Next  bool   `json:"requires_2fa"`
		TTL   int64  `json:"expires_in"`
	}
	if action == "totp" {
		s := app.readSession(sid)
		if s.Temp == "" || in.TOTP == "" {
			return nil, expired
		}
		if e := a.post("/auth/login/2fa", obj{"temp_token": s.Temp, "totp_code": in.TOTP}, &res); e != nil {
			return nil, e
		}
	} else if in.Token != "" {
		res.Token = in.Token
	} else {
		if in.Email == "" || in.Password == "" {
			return nil, invalid
		}
		if e := a.post("/auth/login", obj{"email": strings.TrimSpace(in.Email), "password": in.Password}, &res); e != nil {
			return nil, e
		}
		if res.Next && res.Temp != "" {
			app.replace(w, sid, Session{Temp: res.Temp, Expires: time.Now().Add(5 * time.Minute)})
			return obj{"requires_2fa": true}, nil
		}
	}
	if res.Token == "" || strings.ContainsAny(res.Token, " \r\n\t") {
		return nil, expired
	}
	a = a.asUser(res.Token)
	u, e := a.me()
	if e != nil {
		return nil, e
	}
	m := app.store.get(u.ID)
	if u.Role != "admin" {
		if _, e = a.checkMember(u, m); e != nil {
			return nil, e
		}
	}
	ttl := 8 * time.Hour
	if res.TTL > 0 {
		ttl = time.Duration(res.TTL) * time.Second
	}
	app.replace(w, sid, Session{UID: u.ID, JWT: res.Token, Expires: time.Now().Add(ttl)})
	return who(u, m), nil
}
func (app *App) apiRequest(w http.ResponseWriter, r *http.Request, action string) (any, error) {
	var in input
	if r.Header.Get("X-Self-Service") != "1" {
		return nil, denied
	}
	if o := r.Header.Get("Origin"); o != "" && !slices.Contains(app.origins, o) {
		return nil, denied
	}
	if x := r.Header.Get("Sec-Fetch-Site"); x != "" && x != "same-origin" {
		return nil, denied
	}
	if action == "members" || action == "me" || action == "dashboard" || action == "entry" {
		if r.Method != "GET" {
			return nil, fail(405, "请求方法无效。")
		}
	} else {
		if r.Method != "POST" {
			return nil, fail(405, "请求方法无效。")
		}
		if r.Header.Get("Origin") == "" {
			return nil, denied
		}
		media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if media != "application/json" {
			return nil, invalid
		}
		// Only the management page is bounded here. All model requests bypass this handler.
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
		d.DisallowUnknownFields()
		if d.Decode(&in) != nil || d.Decode(&struct{}{}) != io.EOF {
			return nil, invalid
		}
	}
	var sid string
	if c, err := r.Cookie(app.cookie()); err == nil {
		sid = c.Value
	}
	switch action {
	case "entry":
		return app.entry(r)
	case "login", "totp":
		if len(r.Header.Values("Authorization")) > 0 {
			return nil, invalid
		}
		return app.login(w, api{ctx: r.Context(), base: app.base, management: app.key}, sid, action, in)
	case "logout":
		app.replace(w, sid, Session{})
		return ok, nil
	}
	a, u, sid, e := app.identify(r, sid)
	if e != nil {
		return nil, e
	}
	if u.Role == "admin" {
		if action == "me" {
			return who(u, Member{}), nil
		}
		return app.admin(a, action, in)
	}
	switch action {
	case "members", "preview", "grant", "access", "revoke":
		return nil, denied
	}
	return app.user(a, u, sid, action, in)
}
func (app *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	ancestors := "'none'"
	h.Set("X-Frame-Options", "DENY")
	if r.URL.Path == "/self/" && r.URL.Query().Get("embed") == "1" {
		ancestors = "'self'"
		h.Set("X-Frame-Options", "SAMEORIGIN")
	}
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; frame-ancestors "+ancestors+"; form-action 'self'; base-uri 'none'; object-src 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	if r.URL.Path == "/self/healthz" {
		h.Set("Content-Type", "application/json")
		io.WriteString(w, `{"status":"ok"}`)
		return
	}
	if !slices.Contains(app.origins, "https://"+r.Host) && !(!app.secure && slices.Contains(app.origins, "http://"+r.Host)) {
		http.Error(w, "Unknown host", 421)
		return
	}
	switch r.URL.Path {
	case menuPage:
		if r.Method != "GET" {
			w.WriteHeader(405)
			return
		}
		if _, err := app.entry(r); err != nil {
			var p *problem
			if errors.As(err, &p) {
				w.WriteHeader(p.status)
			} else {
				w.WriteHeader(502)
			}
			return
		}
		h.Set("Content-Type", "text/markdown; charset=utf-8")
		io.WriteString(w, embeddedPage)
	case "/self/sidebar.css":
		h.Set("Content-Type", "text/css; charset=utf-8")
		w.Write(sidebarCSS)
	case "/self/sidebar.js":
		h.Set("Content-Type", "text/javascript; charset=utf-8")
		w.Write(sidebarJS)
	case "/self":
		http.Redirect(w, r, "/self/", http.StatusTemporaryRedirect)
	case "/self/":
		h.Set("Content-Type", "text/html; charset=utf-8")
		w.Write(html)
	case "/self/portal.css":
		h.Set("Content-Type", "text/css; charset=utf-8")
		w.Write(css)
	case "/self/portal.js":
		h.Set("Content-Type", "text/javascript; charset=utf-8")
		w.Write(js)
	default:
		if !strings.HasPrefix(r.URL.Path, "/self/api/") {
			http.NotFound(w, r)
			return
		}
		h.Set("Content-Type", "application/json; charset=utf-8")
		out, err := app.apiRequest(w, r, strings.TrimPrefix(r.URL.Path, "/self/api/"))
		if err != nil {
			var p *problem
			if !errors.As(err, &p) {
				p = &problem{500, "服务暂时不可用，请稍后重试。"}
			}
			w.WriteHeader(p.status)
			out = obj{"error": p.msg}
		}
		json.NewEncoder(w).Encode(out)
	}
}
func main() {
	gateway := flag.Bool("gateway", false, "serve the Sub2API site with the personal menu")
	bind := flag.String("listen", "127.0.0.1:15937", "loopback address or unix:/socket/path")
	base := flag.String("upstream", "http://127.0.0.1:8080/api/v1", "local Sub2API HTTP endpoint")
	keyfile := flag.String("credential", "", "ADMIN_API_KEY file")
	state := flag.String("state", "members.json", "private state file")
	hosts := flag.String("origins", "", "comma-separated HTTPS origins")
	flag.Parse()
	u, e := url.Parse(*base)
	if e != nil || u.Hostname() != "127.0.0.1" || u.Scheme != "http" || u.Path != "/api/v1" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		log.Fatal("local Sub2API endpoint required")
	}
	f, e := os.ReadFile(*keyfile)
	if e != nil {
		log.Fatal("missing management credential")
	}
	var secret string
	for _, l := range strings.Split(string(f), "\n") {
		if k, v, yes := strings.Cut(l, "="); yes && k == "ADMIN_API_KEY" {
			secret = strings.TrimSpace(v)
		}
	}
	if secret == "" {
		log.Fatal("invalid credential file")
	}
	st, e := openStore(*state)
	if e != nil {
		log.Fatal(e)
	}
	app := &App{base: *base, key: secret, store: st, origins: strings.Split(*hosts, ","), secure: true, sessions: map[string]Session{}}
	for _, o := range app.origins {
		v, err := url.Parse(o)
		if err != nil || v.Host == "" || v.Path != "" || v.User != nil {
			log.Fatal("invalid origin")
		}
		if v.Scheme != "https" {
			if v.Scheme != "http" || v.Hostname() != "127.0.0.1" || len(app.origins) != 1 {
				log.Fatal("HTTPS required")
			}
			app.secure = false
		}
	}
	var l net.Listener
	if name, unix := strings.CutPrefix(*bind, "unix:"); unix {
		if fi, err := os.Lstat(name); err == nil && fi.Mode()&os.ModeSocket != 0 {
			os.Remove(name)
		}
		l, e = net.Listen("unix", name)
	} else {
		host, _, err := net.SplitHostPort(*bind)
		if err != nil || host != "127.0.0.1" {
			log.Fatal("loopback only")
		}
		l, e = net.Listen("tcp", *bind)
	}
	if e != nil {
		log.Fatal(e)
	}
	server := http.Server{Handler: app, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 90 * time.Second}
	if *gateway {
		server.Handler = app.gateway(u)
		server.ReadTimeout = 0 // No deadline on model uploads or streaming responses.
	}
	signalCtx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	go func() { <-signalCtx.Done(); server.Close() }()
	if e = server.Serve(l); e != nil && e != http.ErrServerClosed {
		log.Fatal(e)
	}
}
