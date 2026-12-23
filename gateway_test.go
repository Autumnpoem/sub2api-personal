package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

const siteOrigin = "https://example.org"
const testConfig = `{"site_name":"test","custom_menu_items":[{"id":"docs","label":"Docs","url":"md:docs"}]}`
const mainHTML = `<head><script nonce="unchanged">window.__APP_CONFIG__=` + testConfig + `;</script></head>`

func TestMenuContract(t *testing.T) {
	out, ok := decorateHTML([]byte(mainHTML))
	if !ok || !bytes.Contains(out, []byte(`nonce="unchanged"`)) || bytes.Count(out, []byte(menuAssets)) != 1 {
		t.Fatal("HTML integration failed")
	}
	again, ok := decorateHTML(out)
	if ok || !bytes.Equal(again, out) {
		t.Fatal("duplicate injection")
	}
	for _, raw := range []string{`{}`, `{"custom_menu_items":{}}`, `{"custom_menu_items":[{"id":"sub2-personal"}]}`, `{"custom_menu_items":[{"page_slug":"sub2-personal"}]}`} {
		doc := []byte(strings.Replace(mainHTML, testConfig, raw, 1))
		got, ok := decorateHTML(doc)
		if ok || !bytes.Equal(got, doc) {
			t.Fatal("modified incompatible settings")
		}
	}
	cfg, ok := decorateSettings([]byte(`{"code":0,"data":` + testConfig + `}`))
	var envelope struct {
		Data struct {
			Items []obj `json:"custom_menu_items"`
		}
	}
	if !ok || json.Unmarshal(cfg, &envelope) != nil || len(envelope.Data.Items) != 2 {
		t.Fatal("public settings")
	}
	orig, item := envelope.Data.Items[0], envelope.Data.Items[1]
	if orig["id"] != "docs" || item["id"] != menuID || item["url"] != "md:"+menuID || item["page_slug"] != menuID || item["visibility"] != "user" {
		t.Fatal("menu schema")
	}
	if strings.Contains(embeddedPage, "token") || !strings.Contains(embeddedPage, `src="/self/?embed=1"`) {
		t.Fatal("unexpected embed URL")
	}
}

func TestProxyBoundaries(t *testing.T) {
	const fake = "testing-service-credential"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") == fake {
			t.Error("management key leaked")
		}
		if r.URL.Path == "/api/v1/auth/me" {
			switch r.Header.Get("Authorization") {
			case "Bearer owner":
				io.WriteString(w, `{"code":0,"data":{"role":"admin","status":"active","id":1,"email":"owner@example.org","run_mode":"standard"}}`)
			case "Bearer member":
				io.WriteString(w, `{"code":0,"data":{"role":"user","status":"active","id":2,"email":"member@example.org","run_mode":"standard"}}`)
			default:
				w.WriteHeader(401)
			}
			return
		}
		if r.URL.Path == "/v1/responses" {
			data, _ := io.ReadAll(r.Body)
			if string(data) != "request" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer client" || r.URL.RawQuery != "stream=1" {
				t.Error("model request changed")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: ok\n\n")
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("ETag", "original")
		if r.Header.Get("If-None-Match") != "" {
			w.WriteHeader(304)
			return
		}
		io.WriteString(w, mainHTML)
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	store := &Store{rows: map[int64]Member{}}
	app := &App{base: up.URL + "/api/v1", key: fake, secure: true, origins: []string{siteOrigin}, store: store, sessions: map[string]Session{"legacy": {UID: 1, JWT: "owner", Expires: time.Now().Add(time.Minute)}}}
	g := app.gateway(u)
	run := func(method, path, token string, code int) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, siteOrigin+path, strings.NewReader("request"))
		req.Header.Set("X-Self-Service", "1")
		req.Header.Set("Origin", siteOrigin)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if path == "/dashboard" {
			req.Header.Set("If-None-Match", "original")
		}
		req.AddCookie(&http.Cookie{Name: app.cookie(), Value: "legacy"})
		w := httptest.NewRecorder()
		g.ServeHTTP(w, req)
		if w.Code != code || strings.Contains(w.Body.String(), fake) {
			t.Fatalf("unexpected response %s %d, want %d", path, w.Code, code)
		}
		return w
	}
	doc := run("GET", "/dashboard", "", 200)
	if doc.Header().Get("ETag") != "" || !strings.Contains(doc.Body.String(), menuAssets) {
		t.Fatal("stale page")
	}
	for _, p := range []string{"/v1/models", "/api/v1/admin/settings", "/assets/file.js", "/v1beta/models"} {
		if w := run("GET", p, "", 200); w.Header().Get("ETag") != "original" || w.Body.String() != mainHTML {
			t.Fatal("modified unrelated route", p)
		}
	}
	if w := run("POST", "/v1/responses?stream=1", "client", 200); w.Body.String() != "data: ok\n\n" {
		t.Fatal("changed streaming response")
	}
	run("GET", "/self/api/me", "", 200)
	run("GET", "/self/api/me", "bad", 401)
	run("GET", menuPage, "", 401)
	run("GET", menuPage, "member", 403)
	run("GET", "/self/api/entry", "member", 403)
	run("GET", "/self/api/entry", "owner", 200)
	store.rows[2] = Member{ID: 2, Email: "member@example.org", GroupID: 7, Active: true}
	run("GET", "/self/api/entry", "member", 200)
	run("GET", "/self/api/members", "member", 403)
	if w := run("GET", menuPage, "member", 200); w.Body.String() != embeddedPage || w.Header().Get("Set-Cookie") != "" {
		t.Fatal("frame authorization")
	}
	for path, policy := range map[string]string{"/self/": "DENY", "/self/?embed=1": "SAMEORIGIN"} {
		if w := run("GET", path, "", 200); w.Header().Get("X-Frame-Options") != policy {
			t.Fatal("embedding policy")
		}
	}
}
