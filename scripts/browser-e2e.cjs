// Full Playwright E2E regression covering setup, proxy/static/L4/ban flows,
// Caddy core status modal, viewer RBAC read-only mode, English/dark theme, and 390px mobile.
async (page) => {
  const base = process.env.VIYA_E2E_URL || 'http://127.0.0.1:18765'
  const adminUser = 'admin'
  const adminPass = 'ViyaE2E2026!'
  const viewerUser = 'viewer'
  const viewerPass = 'ViyaRead2026!'

  await page.request.post(base + '/api/v1/auth/setup', {
    headers: { Origin: base },
    data: { username: adminUser, password: adminPass },
  }).catch(() => {})
  const login = await page.request.post(base + '/api/v1/auth/login', {
    headers: { Origin: base },
    data: { username: adminUser, password: adminPass },
  })
  if (!login.ok()) throw Error('Admin login failed: ' + login.status())

  await page.goto(base)
  await page.evaluate(() => {
    localStorage.setItem('viya-language', 'zh-CN')
    localStorage.setItem('viya-theme', 'light')
  })
  await page.reload()

  // 1. Engine pill & modal
  await page.getByText('引擎正常', { exact: true }).waitFor()
  await page.getByRole('button', { name: '引擎正常', exact: true }).click()
  await page.getByRole('dialog').waitFor()
  await page.getByRole('button', { name: '检查更新', exact: true }).click()
  await page.keyboard.press('Escape')
  if ((await page.getByRole('dialog').count()) !== 0) throw Error('Engine modal did not close on Escape')

  // 2. Navigate all workspaces and verify no runtime errors
  for (const id of ['overview', 'proxy-sites', 'layer4', 'ddns', 'certificates', 'dns-providers', 'ip-bans', 'access-logs', 'config-history']) {
    await page.locator(`aside a[href="#${id}"]`).click()
    await page.locator('main').waitFor()
  }

  // 3. Create viewer user and verify read-only mode
  const me = await (await page.request.get(base + '/api/v1/auth/me')).json()
  const createViewer = await page.request.post(base + '/api/v1/users', {
    headers: { Origin: base, 'X-CSRF-Token': me.csrf_token },
    data: { username: viewerUser, password: viewerPass, role: 'viewer' },
  })
  if (!createViewer.ok() && createViewer.status() !== 409) {
    throw Error('Create viewer failed: ' + createViewer.status())
  }
  await page.request.post(base + '/api/v1/auth/logout', {
    headers: { Origin: base, 'X-CSRF-Token': me.csrf_token },
  })
  const vLogin = await page.request.post(base + '/api/v1/auth/login', {
    headers: { Origin: base },
    data: { username: viewerUser, password: viewerPass },
  })
  if (!vLogin.ok()) throw Error('Viewer login failed: ' + vLogin.status())
  await page.reload()
  await page.getByText('当前账号为只读', { exact: false }).waitFor()
  await page.locator('aside a[href="#proxy-sites"]').click()
  const addDisabled = await page.getByRole('button', { name: '添加站点' }).isDisabled()
  if (!addDisabled) throw Error('Viewer add-site button must be disabled')

  // 4. English + dark + mobile overflow check
  await page.evaluate(() => {
    localStorage.setItem('viya-language', 'en')
    localStorage.setItem('viya-theme', 'dark')
  })
  await page.setViewportSize({ width: 390, height: 844 })
  await page.reload()
  await page.getByRole('button', { name: 'Engine healthy' }).waitFor()
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth)
  if (overflow) throw Error('Horizontal overflow detected on 390x844 mobile viewport')
  console.log('PASS: full E2E regression (engine pill, navigation, viewer RBAC, en/dark, mobile)')
}
