// The native Sub2API custom-menu router owns navigation and active state.
// This script only controls visibility. Each privileged endpoint checks access again.
(() => {
  'use strict'
  const selector = 'a[href="/custom/sub2-personal"]'
  const root = document.documentElement
  const read = () => {
    try { return window.localStorage.getItem('auth_token') || '' }
    catch { return '' }
  }
  let checked = '', generation = 0, scheduled = false
  function label() {
    if (root.dataset.sub2Personal !== 'admin') return
    for (const link of document.querySelectorAll(selector)) {
      const el = link.querySelector('.sidebar-label')
      if (el && el.textContent !== '账号池授权') el.textContent = '账号池授权'
      link.setAttribute('aria-label', '账号池授权')
      if (link.hasAttribute('title')) link.title = '账号池授权'
    }
  }
  async function sync(force = false) {
    const token = read()
    if (!force && token === checked) { label(); return }
    if (checked !== token) delete root.dataset.sub2Personal
    checked = token
    const id = ++generation
    if (!token) return
    try {
      const response = await fetch('/self/api/entry', {
        headers: {'X-Self-Service': '1', Authorization: 'Bearer ' + token},
        credentials: 'omit', mode: 'same-origin', cache: 'no-store', redirect: 'error'
      })
      const role = response.ok && (await response.json()).role
      if (generation !== id || token !== read()) return
      if (role === 'user' || role === 'admin') {
        root.dataset.sub2Personal = role
        label()
      } else delete root.dataset.sub2Personal
    } catch {
      if (generation === id) delete root.dataset.sub2Personal
    }
  }
  const observer = new MutationObserver(() => {
    if (scheduled) return
    scheduled = true
    requestAnimationFrame(() => { scheduled = false; sync() })
  })
  observer.observe(document.body, { childList: true, subtree: true })
  window.addEventListener('storage', () => sync())
  window.addEventListener('pageshow', event => sync(event.persisted))
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden) sync(true)
  })
  sync()
})()
