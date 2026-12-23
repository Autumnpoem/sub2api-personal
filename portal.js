'use strict';

const $ = id => document.getElementById(id);
const modal = $('modal');
const endpoint = location.origin + '/v1';
const framed = window !== window.parent;
const embedded = framed || new URLSearchParams(location.search).get('embed') === '1';
const trustedParent = (() => {
  try { return !framed || parent.location.origin === location.origin; }
  catch { return false; }
})();
const root = document.documentElement;
const systemDark = matchMedia('(prefers-color-scheme: dark)');
root.classList.toggle('embedded', embedded);
let viewer, dashboard, confirmAction, toastTimer;
let generation = 0;
let locked = false;
let session = new AbortController();
let sso = embedded || !!hostToken();
let principal, expiryTimer;

function setting(key) {
  try { return localStorage.getItem(key); } catch { return null; }
}
function hostToken() {
  return trustedParent && setting('auth_token') || '';
}
function syncTheme() {
  const theme = setting('theme');
  const dark = framed && trustedParent ? parent.document.documentElement.classList.contains('dark')
    : theme === 'dark' || (theme !== 'light' && systemDark.matches);
  root.classList.toggle('dark', dark);
  document.querySelector('meta[name="theme-color"]').content = dark ? '#101827' : '#f4f7fa';
}

// Only use text nodes for names, addresses, and all data received from the API.
function el(tag, cls, content) {
  const node = document.createElement(tag);
  if (cls) node.className = cls;
  if (content !== undefined) node.textContent = content;
  return node;
}
function icon(name) {
  const ns = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(ns, 'svg');
  const use = document.createElementNS(ns, 'use');
  svg.setAttribute('class', 'icon');
  svg.setAttribute('aria-hidden', 'true');
  use.setAttribute('href', '#i-' + name);
  svg.append(use);
  return svg;
}
function action(label, glyph, cls, fn) {
  const button = el('button', cls);
  button.type = 'button';
  if (glyph) button.append(icon(glyph));
  button.append(label);
  button.addEventListener('click', fn);
  return button;
}
function showError(id, message = '') {
  $(id).textContent = message;
  $(id).hidden = !message;
}
function notify(message) {
  clearTimeout(toastTimer);
  $('toast').textContent = message;
  $('toast').hidden = false;
  toastTimer = setTimeout(() => { $('toast').hidden = true; }, 2600);
}
async function copy(source, button) {
  const value = source.value ?? source.textContent;
  if (!value) return;
  try {
    await navigator.clipboard.writeText(value);
    if (!modal.open) return notify('接口地址已复制');
    button.textContent = '已复制';
  } catch {
    if (source.select) source.select();
    else {
      const range = document.createRange();
      range.selectNodeContents(source);
      getSelection().removeAllRanges();
      getSelection().addRange(range);
    }
    if (modal.open) showError('dialog-error', '浏览器无法自动复制，请手动复制选中的内容。');
    else notify('请手动复制选中的内容');
  }
}
async function request(path, data) {
  const {signal} = session;
  signal.throwIfAborted();
  const token = hostToken();
  if (sso !== !!token) {
    connect();
    signal.throwIfAborted();
  }
  const headers = {'X-Self-Service': '1', 'Accept': 'application/json'};
  if (token) {
    headers.Authorization = 'Bearer ' + token;
    if (path !== 'me' && principal?.id) headers['X-Self-User'] = String(principal.id);
  }
  if (data !== undefined) headers['Content-Type'] = 'application/json';
  let response, result;
  try {
    response = await fetch('/self/api/' + path, {
      signal,
      method: data === undefined ? 'GET' : 'POST',
      credentials: token ? 'omit' : 'same-origin', cache: 'no-store', redirect: 'error',
      referrerPolicy: 'same-origin', headers, body: JSON.stringify(data)
    });
    result = await response.json();
  } catch {
    signal.throwIfAborted();
    if (![401,403].includes(response?.status)) {
      throw new Error('暂时无法连接控制台。请检查网络，并在重试前刷新查看操作结果。');
    }
  }
  signal.throwIfAborted();
  if (token !== hostToken()) {
    connect();
    signal.throwIfAborted();
  }
  if (!response.ok) {
    if (sso && [401,403].includes(response.status)) {
      if (response.status === 403) stopSession('没有访问权限', result?.error || '请联系管理员，为你的主站账号开通个人控制台。');
      else stopSession('主站登录已失效', '请在主站重新登录，再打开个人控制台。');
      signal.throwIfAborted();
    }
    const error = new Error(result?.error || '请求未完成，请稍后重试。');
    error.status = response.status;
    throw error;
  }
  return result;
}
function wipeDialog() {
  for (const form of modal.querySelectorAll('form')) form.reset();
  $('new-key').value = '';
  $('oauth-url').removeAttribute('href');
  $('pool-choices').replaceChildren();
  for (const id of ['subject', 'details', 'warning', 'scope-help', 'key-help']) $(id).textContent = '';
  $('key-group').replaceChildren();
  confirmAction = undefined;
  showError('dialog-error');
}
function closeDialog() {
  if (modal.open) modal.close();
  modal.hidden = false;
  wipeDialog();
}
function showDialog(id, title) {
  showError('dialog-error');
  $('dialog-title').textContent = title;
  for (const part of modal.querySelectorAll(':scope > form, :scope > section')) part.hidden = part.id !== id;
  if (!modal.open) modal.showModal();
  modal.scrollTop = 0;
  const focus = $(id).querySelector('input:not([type=checkbox]), select, a[href], textarea, button[type=submit]');
  focus?.focus();
}
function clearPage() {
  session.abort();
  clearTimeout(expiryTimer);
  clearTimeout(toastTimer);
  generation++;
  viewer = dashboard = undefined;
  closeDialog();
  for (const id of ['accounts', 'keys', 'members', 'subtitle', 'identity', 'footnote',
    'acc-count', 'key-count', 'member-count', 'page-title', 'toast']) $(id).replaceChildren();
  $('identity').removeAttribute('title');
  for (const id of ['workspace', 'splash', 'signin', 'session-notice', 'toast']) $(id).hidden = true;
  $('login').reset();
  $('password').type = 'password';
  $('show-pw').setAttribute('aria-label', '显示密码');
  $('show-pw').replaceChildren(icon('eye'));
  $('totp').reset();
  $('totp').hidden = true;
  $('login').hidden = false;
  showError('auth-error');
  showError('page-error');
}
function signOut() {
  clearPage();
  principal = undefined;
  session = new AbortController();
  $('signin').hidden = false;
}
function stopSession(title, message) {
  clearPage();
  principal = undefined;
  $('notice-title').textContent = title;
  $('notice-message').textContent = message;
  $('home').hidden = embedded;
  $('reconnect').hidden = !trustedParent;
  $('session-notice').hidden = false;
}
function sameUser(user) {
  return !principal || (principal.id === user.id && principal.email === user.email && principal.role === user.role);
}
// Sub2API records an absolute millisecond expiry. The server makes the final decision.
function watchExpiry() {
  clearTimeout(expiryTimer);
  const remaining = Number(setting('token_expires_at')) - Date.now();
  if (!sso || !viewer || !(remaining > 0)) return;
  expiryTimer = setTimeout(remaining > 2147483647 ? watchExpiry : recheck, Math.min(remaining, 2147483647));
}
async function recheck() {
  if (!viewer || !sso) return;
  try {
    const user = await request('me');
    if (!sameUser(user)) stopSession('主站账号已变更', '请确认当前登录的主站账号，再重新连接。');
  } catch (e) {
    if (e.name !== 'AbortError') stopSession('无法确认主站登录状态', e.message);
  }
}
async function connect(renew = false) {
  // Hide an open form during automatic refresh. Restore it only for the same verified user.
  if (renew && sso && viewer && hostToken() && modal.open && !locked) {
    session.abort();
    clearTimeout(expiryTimer);
    $('workspace').hidden = $('toast').hidden = modal.hidden = true;
  } else clearPage();
  if (!trustedParent) return stopSession('无法打开个人控制台', '请通过同一站点的 Sub2API 侧边栏访问。');
  // Once a host session is present, never silently fall back to a previous portal cookie.
  sso = sso || !!hostToken();
  if (sso && !hostToken()) return stopSession('主站未登录', '请在主站登录，再打开个人控制台。');
  session = new AbortController();
  $('splash').hidden = false;
  try {
    const user = await request('me');
    if (!sameUser(user)) return stopSession('主站账号已变更', '请确认当前登录的主站账号，再重新连接。');
    await showSession(user);
  } catch (e) {
    if (e.name === 'AbortError') return;
    if (sso && !$('splash').hidden) return stopSession('无法连接个人控制台', e.message);
    if (!viewer) {
      signOut();
      if (e.status === 401) return;
    }
    report(e);
  }
}
function report(error) {
  if (error.name === 'AbortError') return;
  if (error.status === 401 && viewer) signOut();
  const id = modal.open ? 'dialog-error' : viewer ? 'page-error' : 'auth-error';
  showError(id, error.message || '操作失败，请稍后重试。');
  if (modal.open) $(id).scrollIntoView({block:'nearest'});
}
// Serialize changes to avoid creating duplicate keys or missing a one-time result.
async function run(fn, button) {
  if (locked) return;
  locked = true;
  const label = button?.textContent;
  const region = modal.open ? modal : viewer ? $('workspace') : $('signin');
  region.setAttribute('aria-busy', 'true');
  if (button) {
    button.disabled = true;
    button.setAttribute('aria-label', label + '，处理中');
  }
  showError(modal.open ? 'dialog-error' : viewer ? 'page-error' : 'auth-error');
  try { await fn(); }
  catch (e) { report(e); }
  finally {
    region.removeAttribute('aria-busy');
    locked = false;
    if (button) {
      button.disabled = false;
      button.removeAttribute('aria-label');
    }
  }
}
function onSubmit(id, fn) {
  $(id).addEventListener('submit', event => {
    event.preventDefault();
    run(fn, event.submitter);
  });
}
function onClick(id, fn) {
  $(id).addEventListener('click', event => run(fn, event.currentTarget));
}
function requiredText(id, label) {
  const value = $(id).value.trim();
  if (!value) { $(id).focus(); throw new Error('请填写' + label + '。'); }
  return value;
}
function dateText(value, withTime = false) {
  if (!value) return '';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return '';
  const options = withTime
    ? {month:'numeric', day:'numeric', hour:'2-digit', minute:'2-digit', hour12:false}
    : {year:'numeric', month:'2-digit', day:'2-digit'};
  return date.toLocaleString('zh-CN', options);
}
function showSession(user) {
  if (!sso && user.requires_2fa) {
    $('login').hidden = true;
    $('password').value = '';
    $('totp').hidden = false;
    $('otp').focus();
    return;
  }
  if (!['admin','user'].includes(user.role)) throw new Error('当前账号未获得访问权限。');
  viewer = user;
  principal = {id:user.id, email:user.email, role:user.role};
  watchExpiry();
  const admin = viewer.role === 'admin';
  $('login').reset(); $('totp').reset();
  $('signin').hidden = $('splash').hidden = true;
  $('workspace').hidden = modal.hidden = false;
  $('user').hidden = $('admin').hidden = true;
  $('identity').textContent = viewer.email;
  $('identity').title = viewer.email;
  $('logout').hidden = sso;
  $('return-home').hidden = !sso;
  $('page-title').textContent = admin ? '授权管理' : '我的账号池';
  $('subtitle').textContent = admin ? '按邮箱开通现有用户，管理每个人可用的账号池。' : '正在获取专属账号池…';
  $('footnote').textContent = admin ? '个人标准池沿用站内余额计费。取消公共池授权会保留相应密钥，但密钥无法再调用该池。' : '自己添加的账号仅加入你的专属分组。';
  return refresh();
}
async function refresh() {
  const current = ++generation;
  const admin = viewer.role === 'admin';
  const data = await request(admin ? 'members' : 'dashboard');
  if (current !== generation) return;
  if (admin) {
    const members = data.members || [];
    $('member-count').textContent = members.length;
    populate('members', members.map(m => memberRow(m, data.public_groups || [])), 'person', '还没有授权用户', '点击“授权用户”，输入现有 Sub2API 用户的完整邮箱。');
    $('admin').hidden = false;
  } else {
    dashboard = data;
    const accounts = data.accounts || [], keys = data.keys || [];
    const privateGroup = data.groups?.find(g => g.id === data.group_id);
    const billing = data.billing === 'subscription' ? '订阅计费' : data.billing === 'standard' && Number.isFinite(data.balance)
      ? '余额 ' + data.balance.toLocaleString('zh-CN', {style:'currency', currency:'USD', maximumFractionDigits:6}) : '';
    $('subtitle').textContent = ['专属分组 ' + (privateGroup?.name || '#' + data.group_id), billing].filter(Boolean).join('  ·  ');
    $('acc-count').textContent = accounts.length;
    $('key-count').textContent = keys.length;
    populate('accounts', accounts.map(accountRow), 'stack', '还没有接入 OpenAI 账号', '点击“添加账号”完成授权，或导入自己的 Codex auth.json。');
    populate('keys', keys.map(keyRow), 'key', '还没有 API 密钥', '创建密钥后，将它和上方的接口地址填入客户端。');
    $('user').hidden = false;
  }
}
function populate(id, rows, glyph, title, help) {
  if (rows.length) return $(id).replaceChildren(...rows);
  const empty = el('div', 'empty');
  empty.append(icon(glyph), el('strong','',title), el('p','',help));
  $(id).replaceChildren(empty);
}
function statusPill(status) {
  const texts = {active:'正常', enabled:'正常', disabled:'已禁用', inactive:'未启用', expired:'已过期', error:'异常', quota_exhausted:'额度已用完', paused:'已暂停', revoked:'已撤销', authorized:'已授权', missing:'主站用户不存在', unverified:'待核对'};
  const tone = ['active','enabled','authorized'].includes(status) ? 'good' : ['error','quota_exhausted','expired'].includes(status) ? 'warn' : '';
  return el('span','pill ' + tone, Object.hasOwn(texts, status) ? texts[status] : '状态未知');
}
function heading(name, status) {
  const lead = el('div','leading');
  const line = el('div','name');
  line.append(el('strong','',name), statusPill(status));
  lead.append(line);
  return lead;
}
function quota(label, window) {
  const box = el('div','quota');
  const line = el('div','label');
  line.append(el('span','',label));
  const used = window?.used_percent;
  box.append(line);
  if (!Number.isFinite(used)) {
    box.append(el('div','meta','暂无用量数据'));
    return box;
  }
  const percent = used.toLocaleString('zh-CN',{maximumFractionDigits:2}) + '%';
  line.append(el('b','', '已用 ' + percent));
  const bar = el('progress');
  bar.max = 100;
  bar.value = used;
  bar.setAttribute('aria-label', label + '已用 ' + percent);
  box.append(bar);
  const reset = window.reset_at && dateText(window.reset_at * 1000, true);
  if (reset) box.append(el('div','meta',reset + ' 重置'));
  return box;
}
async function change(path, data, message) {
  await request(path, data);
  closeDialog();
  notify(message);
  await refresh();
}
function confirmTask(title, subject, details, warning, label, fn, dangerous = true) {
  $('subject').textContent = subject;
  $('details').textContent = details;
  $('warning').textContent = warning;
  $('warning').hidden = !warning;
  $('confirm-btn').textContent = label;
  $('confirm-btn').className = dangerous ? 'danger' : 'primary';
  $('permissions').hidden = true;
  confirmAction = fn;
  showDialog('confirm', title);
  modal.querySelector('#confirm [data-close]').focus();
}
function accountRow(account) {
  const row = el('div','row account');
  const {id, name, email, plan_type, status, schedulable} = account;
  const lead = heading(name, !schedulable && status === 'active' ? 'paused' : status);
  lead.append(el('div','meta',[email,plan_type].filter(Boolean).join(' · ')));
  const limits = el('div','limits');
  limits.append(quota('5 小时', account.five_hour), quota('每周', account.weekly));
  const tools = el('div','tools');
  tools.append(
    action(schedulable ? '暂停' : '恢复', schedulable ? 'pause' : 'play','lite', e => run(
      () => change('account/status', {id,schedulable:!schedulable}, schedulable ? '已暂停调用' : '已恢复调用'), e.currentTarget
    )),
    action('删除','trash','lite remove', () => confirmTask(
      '删除账号', name, '此操作会将该账号从 Sub2API 移除，不会注销你的 OpenAI 账号。',
      '删除后，专属分组的密钥将无法再调用该账号。', '删除账号',
      () => change('account/delete', {id}, '已删除账号')
    ))
  );
  row.append(lead, limits, tools);
  return row;
}
function groupName(group) {
  const kind = group.id === dashboard.group_id ? '专属' : '公共';
  return kind + ' · ' + group.name + (group.platform ? ' / ' + group.platform : '');
}
function keyRow(key) {
  const row = el('div','row key');
  const lead = heading(key.name, key.status);
  lead.append(el('code','',key.masked));
  const info = el('div','context');
  const group = dashboard.groups.find(g => g.id === key.group_id);
  info.append(el('div','',group ? groupName(group) : '已失去分组权限，暂不可用'));
  const date = dateText(key.created_at);
  if (date) info.append(el('div','meta','创建于 ' + date));
  const tools = el('div','tools');
  tools.append(action('删除','trash','lite remove', () => confirmTask(
    '删除 API 密钥', key.name, key.masked, '此密钥会立即失效。正在使用它的客户端需要更换密钥。', '删除密钥',
    () => change('key/delete', {id:key.id}, '已删除密钥')
  )));
  row.append(lead, info, tools);
  return row;
}
function memberRow(member, options) {
  const {id, email, active, group_id} = member;
  const row = el('div','row member');
  const lead = heading(email, member.missing ? 'missing' : member.unverified ? 'unverified' : active ? 'authorized' : 'revoked');
  lead.append(el('div','meta','用户 #' + id + ' · 专属分组 #' + group_id));
  const info = el('div','context');
  if (member.missing || member.unverified) {
    info.textContent = member.missing ? '仅保留原分组记录' : '无法核对主站身份，请刷新或在主站检查该用户。';
    row.append(lead, info);
    return row;
  }
  const ids = member.public_group_ids || [];
  const pools = ids.map(id => options.find(g => g.id === id)?.name || '#' + id);
  info.append(el('div','',active ? pools.length ? '可用公共池' : '仅限专属池' : '无调用权限'));
  if (active && pools.length) info.append(el('div','meta',pools.join('、')));
  const tools = el('div','tools');
  if (active) {
    tools.append(
      action('编辑公共池',null,'small', () => scopeDialog(member, options, true)),
      action('撤销',null,'lite remove', () => confirmTask(
        '撤销用户授权',email,'用户将无法进入个人控制台，专属池和已授权公共池也将停止供其调用。',
        '保留账号和密钥数据，不恢复之前的共享权限。', '撤销授权',
        () => change('revoke',{id},'已撤销授权')
      ))
    );
  } else {
    tools.append(action('重新授权',null,'small', e => run(() => preview(email),e.currentTarget)));
  }
  row.append(lead, info, tools);
  return row;
}
async function preview(email) {
  const data = await request('preview',{email});
  scopeDialog(data, data.public_groups || [], false);
}
function scopeDialog(user, options, editing) {
  const {email, id} = user;
  const title = editing ? '编辑公共池' : '确认授权';
  const details = editing ? '用户 #' + id + ' 的专属账号池始终可用。'
    : '用户 #' + id + '  ·  当前公开分组权限' + (user.public_access ? '已开放' : '受限') +
      '\n其他授权分组 ' + user.other_groups + ' 个，可能受影响的密钥 ' + user.affected_keys + ' 个。';
  const warning = editing ? '取消某个公共池的授权后，关联密钥会保留，但无法再调用该池。'
    : '个人标准池沿用站内余额计费。原有权限会替换为专属池及本次勾选的公共池。失去权限的密钥会保留，但无法调用。重新授权会恢复专属池及其密钥。';
  confirmTask(title,email,details,warning,editing ? '保存权限' : '确认授权', () => {
    const enabled = $('public-toggle').checked;
    const public_group_ids = enabled
      ? Array.from($('pool-choices').querySelectorAll('input:checked'), node => Number(node.value)) : [];
    if (enabled && !public_group_ids.length) throw new Error('请至少选择一个公共分组，或关闭公共池权限。');
    return editing
      ? change('access', {id,public_group_ids}, '已更新公共池权限')
      : change('grant', {id,email,public_group_ids}, '已开通个人控制台');
  },false);
  const ids = editing ? user.public_group_ids || [] : [];
  $('permissions').hidden = false;
  $('public-toggle').disabled = !options.length;
  $('public-toggle').checked = ids.length > 0 && options.length > 0;
  $('pool-choices').replaceChildren(...options.map(g => {
    const label = el('label','check');
    const box = el('input');
    box.type = 'checkbox';
    box.value = String(g.id);
    box.checked = ids.includes(g.id);
    label.append(box,el('span','',g.name + ' · ' + g.platform + ' · #' + g.id));
    return label;
  }));
  updateScope();
}
function updateScope() {
  const toggle = $('public-toggle');
  $('pool-choices').hidden = !toggle.checked;
  $('scope-help').textContent = toggle.disabled ? '暂无可选公共分组。'
    : toggle.checked ? '仅开放选中的公共分组。用户添加的账号仍归个人专属池。' : '仅允许使用本人的专属账号池。';
}
function mode(json) {
  $('switch-oauth').setAttribute('aria-pressed',String(!json));
  $('switch-json').setAttribute('aria-pressed',String(json));
  $('file-mode').hidden = !json;
  $('oauth-mode').hidden = json;
  $('add-btn').textContent = json ? '导入账号' : '开始授权';
  showError('dialog-error');
}
function keyHelp() {
  const own = Number($('key-group').value) === dashboard.group_id;
  $('key-help').textContent = own ? '此密钥只调用你的专属账号池。创建后请立即复制并保存。'
    : '此密钥只调用选中的公共池。管理员收回该分组权限后，密钥将无法调用。';
}
onSubmit('login', async () => {
  const data = {email:requiredText('email','邮箱'),password:$('password').value};
  const session = await request('login', data);
  return showSession(session);
});
$('show-pw').onclick = () => {
  const reveal = $('password').type === 'password';
  $('password').type = reveal ? 'text' : 'password';
  $('show-pw').setAttribute('aria-label',reveal ? '隐藏密码' : '显示密码');
  $('show-pw').replaceChildren(icon(reveal ? 'eyeoff' : 'eye'));
};
onSubmit('totp',async () => showSession(await request('totp',{totp_code:requiredText('otp','验证码')})));
onClick('back',signOut);
onClick('logout',async () => {
  try { await request('logout', {}); }
  catch (e) { if (e.status !== 401) throw e; }
  signOut();
  notify('已退出个人控制台');
});
onClick('reload',refresh);
$('endpoint').textContent = endpoint;
$('copy-endpoint').onclick = e => copy($('endpoint'), e.currentTarget);
$('copy-key').onclick = e => copy($('new-key'), e.currentTarget);
for (const button of modal.querySelectorAll('[data-close]')) {
  button.onclick = () => { if (!locked) closeDialog(); };
}
modal.addEventListener('cancel',event => {
  event.preventDefault();
  if (!locked) closeDialog();
});
onClick('open-invite', () => showDialog('invite','授权用户'));
onSubmit('invite', () => preview(requiredText('user-email','邮箱')));
$('public-toggle').onchange = updateScope;
onSubmit('confirm', () => confirmAction());
onClick('open-create', () => {
  $('key-group').replaceChildren(...dashboard.groups.map(g => new Option(groupName(g),String(g.id))));
  $('key-group').value = String(dashboard.group_id);
  keyHelp();
  showDialog('create','创建 API 密钥');
});
$('key-group').onchange = keyHelp;
onSubmit('create',async () => {
  const name = requiredText('key-name','密钥名称');
  const group_id = Number($('key-group').value);
  const {key} = await request('key/create',{name,group_id});
  $('new-key').value = key;
  $('copy-key').replaceChildren(icon('copy'),'复制密钥');
  showDialog('created','密钥已创建');
  // Reload data independently so the one-time key remains available even during a network error.
  refresh().catch(e => { if (viewer && e.name !== 'AbortError') showError('page-error', e.message); });
});
onClick('open-add', () => { mode(false); showDialog('add','添加 OpenAI 账号'); });
onClick('switch-json', () => mode(true));
onClick('switch-oauth', () => mode(false));
$('file').onchange = () => { if ($('file').files[0]) $('content').value = ''; };
$('content').oninput = () => { if ($('content').value) $('file').value = ''; };
onSubmit('add',async () => {
  const name = requiredText('acc-name','账号名称');
  if (!$('file-mode').hidden) {
    const {signal} = session;
    const file = $('file').files[0];
    const content = file ? await file.text() : requiredText('content','JSON 内容');
    signal.throwIfAborted();
    let obj;
    try { obj = JSON.parse(content); } catch { throw new Error('无法解析 JSON，请检查文件或粘贴的内容。'); }
    if (!obj || typeof obj !== 'object' || Array.isArray(obj)) throw new Error('每次只能导入一个账号，请使用单个 JSON 对象。');
    return change('import',{name,content},'已导入账号');
  }
  const {auth_url} = await request('oauth/start',{name});
  let url;
  try { url = new URL(auth_url); } catch { throw new Error('未能获取有效授权地址。'); }
  if (url.origin !== 'https://auth.openai.com' || url.pathname !== '/oauth/authorize' || url.username || url.password) {
    throw new Error('授权链接不属于 OpenAI，请联系管理员。');
  }
  $('content').value = $('file').value = '';
  $('oauth-url').href = url.href;
  showDialog('finish','完成 OpenAI 授权');
});
onSubmit('finish', () => {
  const callback = requiredText('callback','回调地址');
  let url;
  try { url = new URL(callback); } catch { throw new Error('请粘贴完整的回调地址。'); }
  if (url.origin !== 'http://localhost:1455' || url.pathname !== '/auth/callback' ||
      !url.searchParams.get('code') || !url.searchParams.get('state')) {
    throw new Error('请粘贴授权完成后包含 code 和 state 的完整回调地址。');
  }
  return change('oauth/finish',{callback},'已绑定账号');
});
if (framed && trustedParent) {
  new MutationObserver(syncTheme).observe(parent.document.documentElement, {attributes:true, attributeFilter:['class']});
}
systemDark.addEventListener('change', syncTheme);
window.addEventListener('storage', event => {
  if (event.key === 'theme' || event.key === null) syncTheme();
  if (event.key === 'token_expires_at') watchExpiry();
  if (event.key !== 'auth_token' && event.key !== null) return;
  if (!session.signal.aborted && (sso || hostToken())) connect(true);
});
window.addEventListener('pagehide', clearPage);
window.addEventListener('pageshow', event => { if (event.persisted) connect(); });
document.addEventListener('visibilitychange', () => {
  if (document.visibilityState === 'visible') recheck();
});
$('reconnect').onclick = () => connect();
syncTheme();
connect();
