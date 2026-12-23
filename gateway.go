package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"io"
	"log"
	"mime"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

//go:embed sidebar.js
var sidebarJS []byte

//go:embed sidebar.css
var sidebarCSS []byte

const menuID = "sub2-personal"
const menuPage = "/api/v1/pages/" + menuID
const publicSettings = "/api/v1/settings/public"
const embeddedPage = `<iframe title="个人账号池" src="/self/?embed=1" width="100%" height="100%" frameborder="0"></iframe>`
const menuAssets = `<link rel="stylesheet" href="/self/sidebar.css"><script defer src="/self/sidebar.js"></script>`
const iconSVG = `<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="9" cy="7" r="4"/><path d="M2 21v-2a6 6 0 0 1 6-6h2a6 6 0 0 1 3 .8M17 7a4 4 0 0 1 0 7m-2 4h7m-3.5-3.5v7"/></svg>`

type rawJSON = map[string]json.RawMessage

// Only decorate response copies. Leave settings from newer, unrecognized
// versions untouched. Never send site credentials to a URL-mode custom page.
func withMenu(raw []byte) ([]byte, bool) {
	var config rawJSON
	if json.Unmarshal(raw, &config) != nil {
		return raw, false
	}
	var items []json.RawMessage
	if json.Unmarshal(config["custom_menu_items"], &items) != nil {
		return raw, false
	}
	for _, item := range items {
		var m struct {
			ID   string `json:"id"`
			Slug string `json:"page_slug"`
			URL  string `json:"url"`
		}
		if json.Unmarshal(item, &m) != nil || m.ID == menuID || m.Slug == menuID || m.URL == "md:"+menuID {
			return raw, false
		}
	}
	entry, _ := json.Marshal(obj{
		"id": menuID, "label": "个人账号池", "visibility": "user", "sort_order": 10000,
		"icon_svg": iconSVG, "page_slug": menuID, "url": "md:" + menuID,
	})
	config["custom_menu_items"], _ = json.Marshal(append(items, entry))
	out, err := json.Marshal(config)
	return out, err == nil
}

func decorateHTML(b []byte) ([]byte, bool) {
	const marker = "window.__APP_CONFIG__="
	i := bytes.Index(b, []byte(marker))
	if i < 0 {
		return b, false
	}
	i += len(marker)
	var raw json.RawMessage
	if json.NewDecoder(bytes.NewReader(b[i:])).Decode(&raw) != nil {
		return b, false
	}
	start := bytes.Index(b[i:], raw)
	if start < 0 {
		return b, false
	}
	tail := b[i+start+len(raw):]
	headEnd := bytes.Index(tail, []byte("</head>"))
	if headEnd < 0 || !bytes.Contains(tail[:headEnd], []byte("</script>")) {
		return b, false
	}
	updated, ok := withMenu(raw)
	if !ok {
		return b, false
	}
	return bytes.Join([][]byte{b[:i+start], updated, tail[:headEnd], []byte(menuAssets), tail[headEnd:]}, nil), true
}

func decorateSettings(b []byte) ([]byte, bool) {
	var envelope rawJSON
	if json.Unmarshal(b, &envelope) != nil {
		return b, false
	}
	data, ok := withMenu(envelope["data"])
	if !ok {
		return b, false
	}
	envelope["data"] = data
	updated, err := json.Marshal(envelope)
	return updated, err == nil
}

func documentPath(p string) bool {
	for _, prefix := range []string{"/api/", "/v1/", "/v1beta/", "/assets/", "/backend-api/", "/openai/", "/anthropic/", "/gemini/"} {
		if strings.HasPrefix(p, prefix) {
			return false
		}
	}
	return !strings.Contains(p[strings.LastIndex(p, "/")+1:], ".") || p == "/index.html"
}

func rewriteUI(res *http.Response) error {
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Encoding") != "" {
		return nil
	}
	media, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	settings := res.Request.URL.Path == publicSettings
	if settings && media != "application/json" || !settings && media != "text/html" {
		return nil
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil {
		return err
	}
	decorate := decorateHTML
	if settings {
		decorate = decorateSettings
	}
	if b, ok := decorate(body); ok {
		body = b
		for _, k := range []string{"ETag", "Last-Modified", "Content-MD5", "Digest", "Accept-Ranges"} {
			res.Header.Del(k)
		}
		res.Header.Set("Cache-Control", "no-store")
	}
	res.Body = io.NopCloser(bytes.NewReader(body))
	res.ContentLength = int64(len(body))
	res.Header.Set("Content-Length", strconv.Itoa(len(body)))
	return nil
}

// The standalone gateway can be used directly behind an existing HTTPS proxy.
// With a managed edge, model traffic and administrative APIs stay on the edge.
func (app *App) gateway(up *url.URL) http.Handler {
	proxy := httputil.ReverseProxy{
		Transport: &http.Transport{DisableCompression: true, MaxIdleConnsPerHost: 32},
		ErrorLog:  log.New(io.Discard, "", 0),
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "Upstream unavailable", http.StatusBadGateway)
		},
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL.Scheme = up.Scheme
			p.Out.URL.Host = up.Host
			p.Out.Host = p.In.Host
			p.Out.URL.RawQuery = p.In.URL.RawQuery
			p.Out.Header["X-Forwarded-For"] = p.In.Header.Values("X-Forwarded-For")
			p.SetXForwarded()
			if app.secure {
				p.Out.Header.Set("X-Forwarded-Proto", "https")
			}
		},
	}
	ui := proxy
	ui.Rewrite = func(p *httputil.ProxyRequest) {
		proxy.Rewrite(p)
		p.Out.Header.Set("Accept-Encoding", "identity")
		p.Out.Header.Del("If-None-Match")
		p.Out.Header.Del("If-Modified-Since")
	}
	ui.ModifyResponse = rewriteUI
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == menuPage || p == "/self" || strings.HasPrefix(p, "/self/") {
			app.ServeHTTP(w, r)
			return
		}
		if r.Method == "GET" && (p == publicSettings || documentPath(p)) && (slices.Contains(app.origins, "https://"+r.Host) || !app.secure && slices.Contains(app.origins, "http://"+r.Host)) {
			ui.ServeHTTP(w, r)
			return
		}
		proxy.ServeHTTP(w, r)
	})
}
