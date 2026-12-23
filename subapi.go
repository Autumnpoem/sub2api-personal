package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type obj = map[string]any
type problem struct {
	status int
	msg    string
}

func (p *problem) Error() string        { return p.msg }
func fail(status int, msg string) error { return &problem{status, msg} }

var denied = fail(403, "当前账号未获自助管理权限，请联系管理员。")
var drift = fail(409, "Sub2API 的分组或授权与控制台记录不一致。已停止本次操作，请管理员检查。")
var unavailable = fail(502, "Sub2API 暂时不可用或接口响应有变化，请稍后重试。")
var invalid = fail(400, "请检查提交的内容。")
var expired = fail(401, "登录已过期，请重新登录。")
var ok = obj{"ok": true}

type api struct {
	ctx        context.Context
	base       string
	jwt        string
	management string
}

func (a api) asUser(jwt string) api { a.jwt = jwt; return a }
func (a api) asService() api        { a.jwt = ""; return a }

var httpClient = &http.Client{
	Transport: &http.Transport{MaxIdleConnsPerHost: 16, IdleConnTimeout: 90 * time.Second},
	Timeout:   90 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
}

// All paths are chosen by this process. Never forward browser headers, arbitrary
// URLs, upstream diagnostics, or the administrator credential to the browser.
func (a api) call(method, path string, body, out any) error {
	var src io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return invalid
		}
		src = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(a.ctx, method, a.base+path, src)
	if err != nil {
		return unavailable
	}
	if a.jwt != "" {
		req.Header.Set("Authorization", "Bearer "+a.jwt)
	} else if strings.HasPrefix(path, "/admin/") {
		req.Header.Set("x-api-key", a.management)
	}
	if src != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return unavailable
	}
	defer resp.Body.Close()
	var envelope struct {
		Code *int
		Data json.RawMessage
	}
	decErr := json.NewDecoder(resp.Body).Decode(&envelope)
	if resp.StatusCode == 429 {
		return fail(429, "请求过于频繁，请稍后重试。")
	}
	if resp.StatusCode == 423 {
		return fail(423, "请管理员在原站完成合规确认。")
	}
	if resp.StatusCode == 404 {
		return fail(404, "资源不存在或已被移除。")
	}
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		if strings.HasPrefix(path, "/auth/login") {
			return fail(401, "登录未通过，请核对邮箱、密码或验证码。")
		}
		if a.jwt != "" && resp.StatusCode == 401 {
			return expired
		}
		if a.jwt != "" {
			return fail(403, "Sub2API 拒绝了这项操作，请检查账号权限或到主站完成验证。")
		}
		return fail(502, "服务端的管理凭据不可用或权限不足，请联系管理员。")
	}
	if resp.StatusCode >= 500 || resp.StatusCode < 200 || resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return unavailable
	}
	if resp.StatusCode >= 400 || decErr == nil && envelope.Code != nil && *envelope.Code != 0 {
		if strings.HasPrefix(path, "/auth/login") {
			return fail(401, "登录未通过，请核对信息或先到主站登录。")
		}
		return fail(409, "Sub2API 未接受操作，请核对数据、授权状态或是否有同名记录。")
	}
	if decErr != nil || envelope.Code == nil {
		return unavailable
	}
	if out != nil && (len(envelope.Data) == 0 || string(envelope.Data) == "null" || json.Unmarshal(envelope.Data, out) != nil) {
		return unavailable
	}
	return nil
}
func (a api) get(path string, out any) error        { return a.call("GET", path, nil, out) }
func (a api) post(path string, body, out any) error { return a.call("POST", path, body, out) }
func (a api) del(path string) error                 { return a.call("DELETE", path, nil, nil) }
func pageAll[T any](a api, path string) ([]T, error) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	var list []T
	for page := 1; ; page++ {
		var res struct {
			Items []T
			Total *int
		}
		if err := a.get(fmt.Sprintf("%s%spage=%d&page_size=100", path, sep, page), &res); err != nil {
			return nil, err
		}
		if res.Total == nil {
			return nil, unavailable
		}
		list = append(list, res.Items...)
		if len(list) >= *res.Total {
			return list, nil
		}
		if len(res.Items) == 0 {
			return nil, unavailable
		}
	}
}

type User struct {
	ID                  int64
	Role, Email, Status string
	RunMode             string `json:"run_mode"`
	Balance             float64
	Allowed             []int64 `json:"allowed_groups"`
	Restrict            *bool   `json:"restrict_public_groups"`
}
type Group struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	Platform        string `json:"platform"`
	Status          string `json:"status"`
	Exclusive       *bool  `json:"is_exclusive"`
	Billing         string `json:"subscription_type"`
	Fallback        *int64 `json:"fallback_group_id"`
	InvalidFallback *int64 `json:"fallback_group_id_on_invalid_request"`
	Routing         bool   `json:"model_routing_enabled"`
}

func (g Group) valid() bool {
	return g.ID > 0 && g.Status == "active" && g.Billing == "standard" && g.Exclusive != nil && g.Fallback == nil && g.InvalidFallback == nil
}
func (g Group) public() bool { return g.valid() && !*g.Exclusive }
func (g Group) personal(id int64) bool {
	return g.ID == id && g.valid() && *g.Exclusive && g.Platform == "openai" && !g.Routing
}
func (g Group) view() obj { return obj{"id": g.ID, "name": g.Name, "platform": g.Platform} }

type Key struct {
	ID                int64
	UserID            int64 `json:"user_id"`
	GroupID           int64 `json:"group_id"`
	Name, Status, Key string
	CreatedAt         string `json:"created_at"`
}

func (a api) me() (User, error) {
	var u User
	if a.jwt == "" {
		return u, expired
	}
	if err := a.get("/auth/me", &u); err != nil {
		return u, err
	}
	if u.ID < 1 || u.Email == "" || u.Status != "active" || (u.Role != "user" && u.Role != "admin") {
		return u, denied
	}
	if u.RunMode != "standard" {
		return u, fail(409, "当前服务需要 Sub2API 标准模式。")
	}
	return u, nil
}
func (a api) user(id int64) (User, error) {
	var u User
	if id < 1 {
		return u, invalid
	}
	e := a.get(fmt.Sprintf("/admin/users/%d", id), &u)
	if e != nil {
		return u, e
	}
	if u.ID != id || u.Restrict == nil || u.Email == "" {
		return u, unavailable
	}
	if u.Role != "user" {
		return u, fail(409, "只允许为普通用户设置个人池，管理员权限保持不变。")
	}
	return u, nil
}
func (a api) findUser(email string) (User, error) {
	var empty User
	if email == "" {
		return empty, invalid
	}
	users, err := pageAll[User](a, "/admin/users?search="+url.QueryEscape(email))
	if err != nil {
		return empty, err
	}
	for _, u := range users {
		if strings.EqualFold(email, u.Email) {
			return a.user(u.ID)
		}
	}
	return empty, fail(404, "没有找到使用这个邮箱的 Sub2API 用户。")
}
func (a api) groups() ([]Group, error) {
	var all []Group
	err := a.get("/admin/groups/all", &all)
	return all, err
}
func (a api) eligibility(u User) error {
	if u.Status != "active" {
		return fail(409, "请先在原站启用该用户。")
	}
	var settings struct {
		Ungrouped *bool `json:"allow_ungrouped_key_scheduling"`
	}
	if e := a.get("/admin/settings", &settings); e != nil {
		return e
	}
	if settings.Ungrouped == nil || *settings.Ungrouped {
		return fail(409, "请先确认原站禁止未分组密钥调度。")
	}
	var page struct{ Total *int }
	if e := a.get(fmt.Sprintf("/admin/subscriptions?user_id=%d&status=active&page=1&page_size=1", u.ID), &page); e != nil {
		return e
	}
	if page.Total == nil {
		return unavailable
	}
	if *page.Total > 0 {
		return fail(409, "该用户有单独的有效订阅，请先在原站处理订阅后再开通。")
	}
	return nil
}
func hasCode(e error, status int) bool { var p *problem; return errors.As(e, &p) && p.status == status }
