package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
)

type Account struct {
	ID                           int64
	Name, Platform, Type, Status string
	Schedulable                  bool
	GroupIDs                     []int64 `json:"group_ids"`
	Credentials                  struct {
		Email string
		Plan  string `json:"plan_type"`
	}
	Extra struct {
		Email     string
		Plan      string   `json:"plan_type"`
		Five      *float64 `json:"codex_5h_used_percent"`
		Week      *float64 `json:"codex_7d_used_percent"`
		FiveReset any      `json:"codex_5h_reset_at"`
		WeekReset any      `json:"codex_7d_reset_at"`
	}
}

func (ac Account) in(gid int64) bool {
	return ac.ID > 0 && ac.Platform == "openai" && ac.Type == "oauth" && len(ac.GroupIDs) == 1 && ac.GroupIDs[0] == gid
}
func window(p *float64, r any) any {
	if p == nil {
		return nil
	}
	w := obj{"used_percent": *p}
	switch t := r.(type) {
	case string:
		if v, e := time.Parse(time.RFC3339, t); e == nil {
			w["reset_at"] = v.Unix()
		}
	case float64:
		w["reset_at"] = int64(t)
	}
	return w
}
func (ac Account) view() obj {
	email, plan := ac.Extra.Email, ac.Extra.Plan
	if email == "" {
		email = ac.Credentials.Email
	}
	if plan == "" {
		plan = ac.Credentials.Plan
	}
	return obj{"id": ac.ID, "name": ac.Name, "email": email, "plan_type": plan, "status": ac.Status,
		"schedulable": ac.Schedulable, "five_hour": window(ac.Extra.Five, ac.Extra.FiveReset), "weekly": window(ac.Extra.Week, ac.Extra.WeekReset)}
}
func (a api) accountViews(m Member) ([]obj, error) {
	// Do not expose an account even if somebody accidentally binds it to
	// the member's group via the original console.
	list, e := pageAll[Account](a, fmt.Sprintf("/admin/accounts?group=%d", m.GroupID))
	if e != nil {
		return nil, e
	}
	views := []obj{}
	for _, ac := range list {
		if !slices.Contains(m.Owned, ac.ID) || !ac.in(m.GroupID) {
			return nil, drift
		}
		views = append(views, ac.view())
	}
	return views, nil
}
func (a api) verifyAccount(gid, id int64) error {
	var ac Account
	if id <= 0 {
		return unavailable
	}
	if e := a.get(fmt.Sprintf("/admin/accounts/%d", id), &ac); e != nil {
		return e
	}
	if ac.ID != id || !ac.in(gid) {
		return drift
	}
	return nil
}
func (app *App) claim(a api, m Member, id int64) error {
	if e := a.verifyAccount(m.GroupID, id); e != nil {
		return e
	}
	if slices.Contains(m.Owned, id) {
		return drift
	}
	m.Owned = append(slices.Clone(m.Owned), id)
	if e := app.store.save(m); e != nil {
		return fail(500, "账号已提交，归属记录保存失败。请勿重复导入，请管理员核对该组。")
	}
	return nil
}

type oauthFlow struct {
	ID, State, Name string
	UserID, GroupID int64
	Started         time.Time
}

func (app *App) start(a api, m Member, sid, name string) (any, error) {
	var result struct {
		URL string `json:"auth_url"`
		ID  string `json:"session_id"`
	}
	if e := a.post("/admin/openai/generate-auth-url", obj{}, &result); e != nil {
		return nil, e
	}
	u, e := url.Parse(result.URL)
	if e != nil || u.Scheme != "https" || u.User != nil || u.Host != "auth.openai.com" || u.Path != "/oauth/authorize" || u.Query().Get("state") == "" || result.ID == "" {
		return nil, unavailable
	}
	app.mu.Lock()
	defer app.mu.Unlock()
	session, found := app.sessions[sid]
	if strings.HasPrefix(sid, "main:") {
		// No main-site access token or refresh token is stored in this record.
		for k, s := range app.sessions {
			if time.Now().After(s.Expires) {
				delete(app.sessions, k)
			}
		}
		session = Session{UID: m.ID, Expires: time.Now().Add(30 * time.Minute)}
	} else if !found {
		return nil, expired
	}
	session.Flow = oauthFlow{result.ID, u.Query().Get("state"), name, m.ID, m.GroupID, time.Now()}
	app.sessions[sid] = session
	return obj{"auth_url": result.URL}, nil
}
func (app *App) finish(a api, m Member, sid, callback string) error {
	u, e := url.Parse(strings.TrimSpace(callback))
	if e != nil || u.Scheme != "http" || u.User != nil || u.Host != "localhost:1455" || u.Path != "/auth/callback" || u.Fragment != "" {
		return fail(400, "请粘贴本次授权后浏览器显示的完整 localhost 回调地址。")
	}
	q, e := url.ParseQuery(u.RawQuery)
	if e != nil || len(q["code"]) != 1 || len(q["state"]) != 1 || q.Get("code") == "" {
		return invalid
	}
	app.mu.Lock()
	s, found := app.sessions[sid]
	f := s.Flow
	if !found || f.ID == "" || f.UserID != m.ID || f.GroupID != m.GroupID || f.State != q.Get("state") || time.Since(f.Started) > 30*time.Minute {
		app.mu.Unlock()
		return fail(400, "授权状态不匹配或已过期，请重新发起授权。")
	}
	s.Flow = oauthFlow{}
	if strings.HasPrefix(sid, "main:") {
		delete(app.sessions, sid)
	} else {
		app.sessions[sid] = s
	}
	app.mu.Unlock()
	var ac struct{ ID int64 }
	if e := a.post("/admin/openai/create-from-oauth", obj{"name": f.Name, "session_id": f.ID, "code": q.Get("code"), "state": f.State,
		"group_ids": []int64{m.GroupID}, "concurrency": 3, "priority": 50}, &ac); e != nil {
		return e
	}
	return app.claim(a, m, ac.ID)
}
func (app *App) importOne(a api, m Member, name, content string) error {
	var record map[string]any
	if json.Unmarshal([]byte(content), &record) != nil || record == nil {
		return fail(400, "请导入单个 Codex auth.json 对象。")
	}
	// Send only credential material needed by the official parser. The browser
	// cannot choose an upstream URL, proxy, scheduling options or target group.
	filtered := obj{}
	for _, k := range []string{"access_token", "accessToken", "token", "id_token", "idToken", "refresh_token", "refreshToken", "expires", "expires_at", "expiresAt"} {
		if v, ok := record[k].(string); ok {
			filtered[k] = v
		}
	}
	if t, ok := record["tokens"].(map[string]any); ok {
		tokens := obj{}
		for _, k := range []string{"access_token", "accessToken", "id_token", "idToken", "refresh_token", "refreshToken"} {
			if v, ok := t[k].(string); ok {
				tokens[k] = v
			}
		}
		filtered["tokens"] = tokens
	}
	source, _ := json.Marshal(filtered)
	var d struct {
		Total, Created, Updated, Failed, Skipped int
		Items                                    []struct {
			Action string
			ID     int64 `json:"account_id"`
		}
	}
	if e := a.post("/admin/accounts/import/codex-session", obj{"name": name, "content": string(source), "group_ids": []int64{m.GroupID},
		"update_existing": false, "skip_default_group_bind": true}, &d); e != nil {
		return e
	}
	if d.Total != 1 || d.Created != 1 || d.Updated != 0 || d.Failed != 0 || d.Skipped != 0 || len(d.Items) != 1 || d.Items[0].Action != "created" {
		return fail(409, "未能导入。请检查文件中是否有有效的 Codex 登录信息，或改用网页授权。")
	}
	return app.claim(a, m, d.Items[0].ID)
}

func (app *App) user(a api, u User, sid, action string, in input) (any, error) {
	st := app.store
	defer st.lock(u.ID)()
	m := st.get(u.ID)
	groups, e := a.checkMember(u, m)
	if e != nil {
		return nil, e
	}
	manager := a.asService()
	if action == "me" {
		return who(u, m), nil
	}
	accounts, e := manager.accountViews(m)
	if e != nil {
		return nil, e
	}
	name := strings.TrimSpace(in.Name)
	switch action {
	case "dashboard":
		keys, e := pageAll[Key](a, "/keys")
		if e != nil {
			return nil, e
		}
		out := []obj{}
		for _, k := range keys {
			if k.UserID != m.ID || !slices.Contains(m.groupIDs(), k.GroupID) {
				continue
			}
			masked := "••••••••"
			if len(k.Key) > 8 {
				masked += k.Key[len(k.Key)-4:]
			}
			out = append(out, obj{"id": k.ID, "group_id": k.GroupID, "name": k.Name, "masked": masked, "status": k.Status, "created_at": k.CreatedAt})
		}
		return obj{"accounts": accounts, "keys": out, "group_id": m.GroupID, "groups": groups, "billing": "standard", "balance": u.Balance}, nil
	case "key/create":
		if name == "" || !slices.Contains(m.groupIDs(), in.GroupID) {
			return nil, fail(403, "请选择已授权的账号池并填写密钥名称。")
		}
		var k Key
		if e := a.post("/keys", obj{"name": name, "group_id": in.GroupID}, &k); e != nil {
			return nil, e
		}
		if k.UserID != u.ID || k.GroupID != in.GroupID || k.ID <= 0 || k.Key == "" {
			return nil, drift
		}
		return obj{"key": k.Key}, nil
	case "key/delete":
		var k Key
		path := fmt.Sprintf("/keys/%d", in.ID)
		if in.ID < 1 {
			return nil, invalid
		}
		if e := a.get(path, &k); e != nil {
			return nil, e
		}
		if k.UserID != m.ID || k.ID != in.ID || !slices.Contains(m.groupIDs(), k.GroupID) {
			return nil, denied
		}
		return ok, a.del(path)
	case "oauth/start":
		return app.start(manager, m, sid, name)
	case "oauth/finish":
		return ok, app.finish(manager, m, sid, in.Callback)
	case "import":
		return ok, app.importOne(manager, m, name, in.Content)
	case "account/delete", "account/status":
		if !slices.Contains(m.Owned, in.ID) {
			return nil, denied
		}
		if e := manager.verifyAccount(m.GroupID, in.ID); e != nil {
			return nil, e
		}
		path := fmt.Sprintf("/admin/accounts/%d", in.ID)
		if action == "account/status" {
			if in.Schedulable == nil {
				return nil, invalid
			}
			return ok, manager.post(path+"/schedulable", obj{"schedulable": *in.Schedulable}, nil)
		}
		if e := manager.del(path); e != nil {
			return nil, e
		}
		m.Owned = slices.DeleteFunc(slices.Clone(m.Owned), func(id int64) bool { return id == in.ID })
		return ok, st.save(m)
	}
	return nil, fail(404, "没有此操作。")
}
