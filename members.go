package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// Only IDs, emails and permission history live here. Upstream credentials
// and API keys remain in Sub2API. One member owns one dedicated group.
type Member struct {
	ID                 int64   `json:"id"`
	Email              string  `json:"email"`
	GroupID            int64   `json:"group_id"`
	Public             []int64 `json:"public_group_ids"`
	Active             bool    `json:"active"`
	Owned              []int64 `json:"accounts"`
	OriginalGroups     []int64 `json:"original_groups"`
	OriginalRestricted bool    `json:"original_restricted"`
}

func (m Member) groupIDs() []int64 {
	if !m.Active {
		return []int64{}
	}
	return append([]int64{m.GroupID}, m.Public...)
}
func (m Member) view() obj {
	return obj{"id": m.ID, "email": m.Email, "group_id": m.GroupID, "active": m.Active, "public_group_ids": m.Public}
}
func (m Member) permits(u User) bool {
	return m.Active && u.ID == m.ID && u.Role == "user" && strings.EqualFold(m.Email, u.Email)
}
func same(a, b []int64) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

type Store struct {
	mu    sync.RWMutex
	path  string
	rows  map[int64]Member
	locks sync.Map
}

func openStore(path string) (*Store, error) {
	st := &Store{path: path, rows: map[int64]Member{}}
	b, e := os.ReadFile(path)
	if errors.Is(e, os.ErrNotExist) {
		return st, nil
	}
	if e != nil {
		return nil, e
	}
	if json.Unmarshal(b, &st.rows) != nil || st.rows == nil {
		return nil, errors.New("invalid member store")
	}
	owners := map[int64]bool{}
	for id, m := range st.rows {
		if id < 1 || id != m.ID || m.GroupID < 1 || m.Email == "" || owners[m.GroupID] {
			return nil, errors.New("invalid or duplicate group binding")
		}
		owners[m.GroupID] = true
	}
	return st, nil
}
func (s *Store) lock(id int64) func() {
	v, _ := s.locks.LoadOrStore(id, new(sync.Mutex))
	l := v.(*sync.Mutex)
	l.Lock()
	return l.Unlock
}
func (s *Store) get(id int64) Member { s.mu.RLock(); defer s.mu.RUnlock(); return s.rows[id] }
func (s *Store) list() []obj {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []obj{}
	var ids []int64
	for id := range s.rows {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		out = append(out, s.rows[id].view())
	}
	return out
}
func (s *Store) save(m Member) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, other := range s.rows {
		if id != m.ID && other.GroupID == m.GroupID {
			return drift
		}
	}
	prev, existed := s.rows[m.ID]
	s.rows[m.ID] = m
	if err := s.commit(); err != nil {
		if existed {
			s.rows[m.ID] = prev
		} else {
			delete(s.rows, m.ID)
		}
		return fail(500, "无法保存控制台授权记录，请管理员检查磁盘和权限。")
	}
	return nil
}
func (s *Store) commit() error {
	dir := filepath.Dir(s.path)
	f, e := os.CreateTemp(dir, ".members-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if e = json.NewEncoder(f).Encode(s.rows); e == nil {
		e = f.Sync()
	}
	if ce := f.Close(); e == nil {
		e = ce
	}
	if e != nil {
		return e
	}
	return os.Rename(f.Name(), s.path)
}

func publicList(groups []Group) []obj {
	out := []obj{}
	for _, g := range groups {
		if g.public() {
			out = append(out, g.view())
		}
	}
	return out
}
func groupsFor(groups []Group, m Member) ([]obj, error) {
	byID := map[int64]Group{}
	for _, g := range groups {
		byID[g.ID] = g
	}
	owned := byID[m.GroupID]
	if !owned.personal(m.GroupID) {
		return nil, drift
	}
	out := []obj{owned.view()}
	seen := map[int64]bool{m.GroupID: true}
	for _, id := range m.Public {
		g := byID[id]
		if !g.public() || seen[id] {
			return nil, drift
		}
		seen[id] = true
		out = append(out, g.view())
	}
	return out, nil
}
func (a api) checkMember(u User, m Member) ([]obj, error) {
	if !m.permits(u) {
		return nil, denied
	}
	current, e := a.asService().user(u.ID)
	if e != nil {
		return nil, e
	}
	if !m.permits(current) || current.Status != "active" || !*current.Restrict || !same(current.Allowed, m.groupIDs()) {
		return nil, drift
	}
	var available []struct{ ID int64 }
	if e := a.get("/groups/available", &available); e != nil {
		return nil, e
	}
	var ids []int64
	for _, g := range available {
		ids = append(ids, g.ID)
	}
	if !same(ids, m.groupIDs()) {
		return nil, drift
	}
	gs, e := a.asService().groups()
	if e != nil {
		return nil, e
	}
	return groupsFor(gs, m)
}
func (a api) setGroups(id int64, restricted bool, ids []int64) error {
	if ids == nil {
		ids = []int64{}
	}
	return a.call("PUT", fmt.Sprintf("/admin/users/%d", id), obj{"allowed_groups": ids, "restrict_public_groups": restricted}, nil)
}
func (s *Store) change(a api, u User, m Member) error {
	// Write through the official user endpoint so Sub2API invalidates old keys'
	// authorization caches as well. Never change a password, balance or role.
	if e := a.setGroups(u.ID, true, m.groupIDs()); e != nil {
		return e
	}
	up, err := a.user(u.ID)
	if err == nil && (*up.Restrict && same(up.Allowed, m.groupIDs()) && strings.EqualFold(up.Email, m.Email)) {
		if err = s.save(m); err == nil {
			return nil
		}
	} else if err == nil {
		err = drift
	}
	if !m.Active {
		// Never undo a successful revocation on a local storage failure.
		return fail(502, "已请求撤销，未能确认同步结果。请核对原站权限并重试撤销。")
	}
	if up.ID == u.ID && strings.EqualFold(up.Email, u.Email) && *up.Restrict && same(up.Allowed, m.groupIDs()) {
		if e := a.setGroups(u.ID, *u.Restrict, u.Allowed); e != nil {
			return fail(502, "授权回滚未完成，请在原站检查此用户分组。")
		}
	}
	return err
}
func (app *App) admin(a api, action string, in input) (any, error) {
	s := app.store
	if action == "members" {
		gs, e := a.groups()
		if e != nil {
			return nil, e
		}
		rows := s.list()
		// Sub2API may have removed a user independently. Keep the binding for
		// audit, but do not present it as a live grant to a replacement user.
		for _, row := range rows {
			_, err := a.user(row["id"].(int64))
			if err != nil {
				var p *problem
				if errors.As(err, &p) && p.status == 404 {
					row["missing"] = true
				} else {
					row["unverified"] = true
				}
			}
		}
		return obj{"members": rows, "public_groups": publicList(gs)}, nil
	}
	if action == "preview" {
		u, e := a.findUser(strings.TrimSpace(in.Email))
		if e != nil {
			return nil, e
		}
		if e = a.eligibility(u); e != nil {
			return nil, e
		}
		existing := s.get(u.ID)
		if existing.Active {
			return nil, fail(409, "该用户已开通，请在成员列表编辑公共池。")
		}
		gs, e := a.groups()
		if e != nil {
			return nil, e
		}
		keys, e := pageAll[Key](a, fmt.Sprintf("/admin/users/%d/api-keys", u.ID))
		if e != nil {
			return nil, e
		}
		n := 0
		for _, k := range keys {
			if k.UserID == u.ID && (existing.GroupID == 0 || k.GroupID != existing.GroupID) {
				n++
			}
		}
		return obj{"id": u.ID, "email": u.Email, "public_access": !*u.Restrict, "other_groups": len(u.Allowed), "affected_keys": n, "public_groups": publicList(gs)}, nil
	}
	if in.ID <= 0 {
		return nil, invalid
	}
	if action != "grant" && action != "access" && action != "revoke" {
		return nil, fail(404, "没有此操作。")
	}
	u, e := a.user(in.ID)
	if e != nil {
		return nil, e
	}
	defer s.lock(u.ID)()
	u, e = a.user(in.ID)
	if e != nil {
		return nil, e
	}
	m := s.get(in.ID)
	if action == "revoke" {
		if !m.Active {
			return nil, invalid
		}
		m.Active = false
		m.Public = []int64{}
		m.Email = u.Email
		if e := s.change(a, u, m); e != nil {
			return nil, e
		}
		app.forget(u.ID)
		return ok, nil
	}
	if action == "grant" && (m.Active || !strings.EqualFold(u.Email, strings.TrimSpace(in.Email))) {
		return nil, fail(409, "用户状态已更改，请重新确认邮箱。")
	}
	if action == "access" && !m.permits(u) {
		return nil, denied
	}
	if in.Public == nil {
		return nil, invalid
	}
	if e := a.eligibility(u); e != nil {
		return nil, e
	}
	gs, e := a.groups()
	if e != nil {
		return nil, e
	}
	publ := map[int64]bool{}
	for _, g := range gs {
		if g.public() {
			publ[g.ID] = true
		}
	}
	for _, id := range in.Public {
		if !publ[id] {
			return nil, fail(400, "请选择可用的公开分组。")
		}
		delete(publ, id)
	}
	if m.GroupID == 0 {
		var g Group
		body := obj{"name": fmt.Sprintf("个人池 · %d", u.ID), "description": "自助控制台创建的独立 OpenAI 账号池", "platform": "openai", "subscription_type": "standard", "is_exclusive": true, "rate_multiplier": 1, "allow_messages_dispatch": true, "require_oauth_only": true}
		if e := a.post("/admin/groups", body, &g); e != nil {
			return nil, e
		}
		if !g.personal(g.ID) {
			return nil, drift
		}
		for _, v := range gs {
			if g.ID == v.ID {
				return nil, drift
			}
		}
		m = Member{ID: u.ID, Email: u.Email, GroupID: g.ID, OriginalGroups: u.Allowed, OriginalRestricted: *u.Restrict, Public: []int64{}}
		if e := s.save(m); e != nil {
			return nil, e
		}
		gs = append(gs, g)
	}
	m.Email = u.Email
	m.Active = true
	m.Public = in.Public
	if _, e := groupsFor(gs, m); e != nil {
		return nil, e
	}
	// Previously created accounts may have been moved by an administrator.
	if _, e := a.accountViews(m); e != nil {
		return nil, e
	}
	if e := s.change(a, u, m); e != nil {
		return nil, e
	}
	return ok, nil
}
