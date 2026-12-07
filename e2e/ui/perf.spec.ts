// UI performance through the `wails dev` dev-server URL (Chromium renderer, real
// Go backend). Opt-in: KAFKALET_UI_PERF=1 npx playwright test perf.spec.ts
// Needs 500+ topics: go run ./e2e/perf/manytopics -n 520
import { test, expect, type Page, type CDPSession } from '@playwright/test'
import { execFileSync, spawn } from 'node:child_process'
import { copyFileSync, existsSync, mkdirSync, writeFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const E2E = join(dirname(fileURLToPath(import.meta.url)), '..')
const TMP = join(E2E, 'results', 'tmp')
const SHOTS = join(E2E, 'screenshots')
const CONFIG = join(TMP, 'ui-home', 'Library', 'Application Support', 'kafkalet')
const RUN = Date.now().toString(36)
const LIVE = `e2e.perf.live.${RUN}`
const results: Record<string, unknown> = {}
mkdirSync(SHOTS, { recursive: true })

test.skip(process.env.KAFKALET_UI_PERF !== '1', 'set KAFKALET_UI_PERF=1')
test.describe.configure({ mode: 'serial' })
test.setTimeout(240_000)

function kafka(container: string, script: string, ...args: string[]) {
  return execFileSync('docker', ['exec', container, `/opt/kafka/bin/${script}`, '--bootstrap-server', 'localhost:29092', ...args], { encoding: 'utf8', timeout: 120_000 })
}
// RSS of the Go side (the wails dev app binary).
function goRssMB(): number | null {
  try {
    const pid = execFileSync('pgrep', ['-f', 'build/bin/kafkalet.app/Contents/MacOS/kafkalet'], { encoding: 'utf8' }).trim().split('\n')[0]
    return Math.round(Number(execFileSync('ps', ['-o', 'rss=', '-p', pid], { encoding: 'utf8' }).trim()) / 1024)
  } catch {
    return null
  }
}
async function jsHeapMB(cdp: CDPSession) {
  const { metrics } = await cdp.send('Performance.getMetrics')
  const m = Object.fromEntries(metrics.map((x: { name: string; value: number }) => [x.name, x.value]))
  return { used: Math.round(m.JSHeapUsedSize / 1048576), total: Math.round(m.JSHeapTotalSize / 1048576), nodes: m.Nodes }
}
// Frame gaps + long tasks while something runs.
async function startJank(page: Page) {
  await page.evaluate(() => {
    const w = window as any
    w.__jank = { maxGap: 0, gaps50: 0, frames: 0, longTasks: 0, longest: 0 }
    let last = performance.now()
    const loop = (t: number) => {
      const g = t - last
      last = t
      w.__jank.frames++
      if (g > w.__jank.maxGap) w.__jank.maxGap = g
      if (g > 50) w.__jank.gaps50++
      w.__jankRaf = requestAnimationFrame(loop)
    }
    w.__jankRaf = requestAnimationFrame(loop)
    w.__jankObs = new PerformanceObserver((l) => {
      for (const e of l.getEntries()) {
        w.__jank.longTasks++
        w.__jank.longest = Math.max(w.__jank.longest, e.duration)
      }
    })
    w.__jankObs.observe({ type: 'longtask' })
  })
}
async function stopJank(page: Page) {
  return page.evaluate(() => {
    const w = window as any
    cancelAnimationFrame(w.__jankRaf)
    w.__jankObs.disconnect()
    const j = w.__jank
    return { frames: j.frames, maxFrameGapMs: Math.round(j.maxGap), framesOver50ms: j.gaps50, longTasks: j.longTasks, longestTaskMs: Math.round(j.longest) }
  })
}
const count = (page: Page) => page.locator('text=/^\\((\\d[\\d,]*\\/)?\\d[\\d,]*\\)$/').first()
const countValue = async (page: Page) => Number(((await count(page).textContent()) ?? '(0)').replace(/[(),]/g, '').split('/').pop())

let page: Page
let cdp: CDPSession

test.beforeAll(async ({ browser }) => {
  page = await browser.newPage({ viewport: { width: 1440, height: 900 } })
  cdp = await page.context().newCDPSession(page)
  await cdp.send('Performance.enable')
  await page.goto('/')
  await page.getByRole('button', { name: 'Switch profile (⌘K)' }).click()
  await page.getByRole('button', { name: 'New Profile' }).click()
  await page.getByPlaceholder('Profile name').fill(`perf-${RUN}`)
  await page.getByPlaceholder('Profile name').press('Enter')
  await page.getByRole('button', { name: 'Add broker' }).click()
  const dlg = page.getByRole('dialog', { name: 'Add Broker' })
  await dlg.getByPlaceholder('kafka-prod').fill('local-plain')
  await dlg.getByPlaceholder('broker1:9092, broker2:9092').fill('127.0.0.1:19092, 127.0.0.1:19093, 127.0.0.1:19094')
  await dlg.getByRole('button', { name: 'Add Broker' }).click()
  await expect(dlg).toBeHidden()
  const f = join(CONFIG, 'profiles.json')
  if (existsSync(f)) copyFileSync(f, join(TMP, `ui-profiles-perf-${RUN}.json`))
  results.idle = { goRssMB: goRssMB(), js: await jsHeapMB(cdp) }
})

test.afterAll(async () => {
  writeFileSync(join(E2E, 'results', 'perf-ui.json'), JSON.stringify(results, null, 2))
  console.log(JSON.stringify(results, null, 2))
})

test('time to list 500+ topics', async () => {
  const t0 = Date.now()
  await page.getByRole('option', { name: /local-plain/ }).click()
  await expect(page.getByText('e2e.perf.0519', { exact: true })).toBeAttached({ timeout: 30_000 })
  const listMs = Date.now() - t0
  const rows = await page.getByText(/^e2e\.perf\.\d{4}$/).count()
  await page.screenshot({ path: join(SHOTS, 'perf-01-529-topics.png') })

  // Filter responsiveness: keystroke → list narrowed.
  const t1 = Date.now()
  await page.getByPlaceholder('Search topics...').fill('0519')
  await expect(page.getByText(/^e2e\.perf\.\d{4}$/)).toHaveCount(1)
  const filterMs = Date.now() - t1
  await page.getByPlaceholder('Search topics...').fill('')
  await expect(page.getByText(/^e2e\.perf\.\d{4}$/)).toHaveCount(rows)

  // Refresh (cache invalidated) with 529 topics.
  const t2 = Date.now()
  await page.getByRole('button', { name: 'Refresh topics' }).click()
  await expect(page.getByRole('button', { name: 'Refresh topics' })).toBeEnabled()
  const refreshMs = Date.now() - t2
  results.topics = { listMs, renderedPerfRows: rows, filterMs, refreshMs, domNodes: (await jsHeapMB(cdp)).nodes }
})

test('observe 60k messages: time, memory, responsiveness', async () => {
  await page.getByPlaceholder('Search topics...').fill('e2e.load')
  await page.getByText('e2e.load', { exact: true }).click()
  const dlg = page.getByRole('dialog', { name: /Observe Topic/ })
  await dlg.getByText('From beginning').click()
  const before = { goRssMB: goRssMB(), js: await jsHeapMB(cdp) }
  await startJank(page)
  let peakGo = 0
  const sampler = setInterval(() => { peakGo = Math.max(peakGo, goRssMB() ?? 0) }, 100)
  const t0 = Date.now()
  await dlg.getByRole('button', { name: 'Start Observing' }).click()
  await expect(count(page)).toBeVisible({ timeout: 30_000 })
  const firstMs = Date.now() - t0
  // Click latency while the stream is being ingested: open the filter popover.
  const c0 = Date.now()
  await page.getByRole('button', { name: 'Filter messages' }).click()
  await expect(page.getByPlaceholder('Type to search...')).toBeVisible()
  const clickMs = Date.now() - c0
  await page.keyboard.press('Escape')
  // Wait until the count stops moving.
  let last = -1, stableSince = Date.now()
  while (Date.now() - stableSince < 3_000 && Date.now() - t0 < 60_000) {
    const v = await countValue(page)
    if (v !== last) { last = v; stableSince = Date.now() }
    await page.waitForTimeout(100)
  }
  const settledMs = stableSince - t0
  clearInterval(sampler)
  const jank = await stopJank(page)
  const after = { goRssMB: goRssMB(), js: await jsHeapMB(cdp) }
  await page.screenshot({ path: join(SHOTS, 'perf-02-observe-60k.png') })

  const r: Record<string, unknown> = { shownCount: last, firstRowMs: firstMs, countSettledMs: settledMs, clickLatencyDuringStreamMs: clickMs, before, after, peakGoRssMB: peakGo, jank }
  results.stream60k = r

  // Scrolling the 10k list (virtualized).
  await page.getByText(/^k-\d+$/).first().hover({ timeout: 5_000 })
  await startJank(page)
  const s0 = Date.now()
  for (let i = 0; i < 40; i++) await page.mouse.wheel(0, 4000)
  await page.waitForTimeout(500)
  r.scrollJank = { ...(await stopJank(page)), wheelEvents: 40, ms: Date.now() - s0 }
  console.log('UI shows', last, 'messages (topic has 60,000; frontend buffer caps at 10,000)')
  await page.getByRole('button', { name: 'Stop session' }).click()
})

test('broker killed mid-stream (live producer)', async () => {
  kafka('kafkalet-e2e-kafka1', 'kafka-topics.sh', '--create', '--topic', LIVE, '--partitions', '6', '--replication-factor', '3')
  await page.getByPlaceholder('Search topics...').fill(LIVE)
  await expect(async () => {
    await page.getByRole('button', { name: 'Refresh topics' }).click()
    await expect(page.getByText(LIVE, { exact: true })).toBeVisible({ timeout: 2_000 })
  }).toPass({ timeout: 30_000 })
  await page.getByText(LIVE, { exact: true }).click()
  const dlg = page.getByRole('dialog', { name: /Observe Topic/ })
  await dlg.getByText('From beginning').click()
  await dlg.getByRole('button', { name: 'Start Observing' }).click()

  // 200 msg/s for 40s from inside broker 1 (acks=all).
  const prod = spawn('docker', ['exec', 'kafkalet-e2e-kafka1', '/opt/kafka/bin/kafka-producer-perf-test.sh', '--topic', LIVE,
    '--num-records', '8000', '--throughput', '200', '--record-size', '200', '--producer-props', 'bootstrap.servers=localhost:29092', 'acks=all'], { stdio: ['ignore', 'pipe', 'pipe'] })
  let prodOut = ''
  prod.stdout.on('data', (d) => (prodOut += d))
  const done = new Promise((r) => prod.on('close', r))

  const timeline: { t: number; n: number }[] = []
  const t0 = Date.now()
  let killedAt = 0, restartedAt = 0, shotTaken = false
  while (Date.now() - t0 < 60_000) {
    const el = Date.now() - t0
    if (!killedAt && el > 10_000) { execFileSync('docker', ['kill', 'kafkalet-e2e-kafka2']); killedAt = el }
    if (killedAt && !restartedAt && el > 30_000) { execFileSync('docker', ['start', 'kafkalet-e2e-kafka2']); restartedAt = el }
    timeline.push({ t: el, n: await countValue(page).catch(() => 0) })
    if (killedAt && !shotTaken && el > killedAt + 5_000) { await page.screenshot({ path: join(SHOTS, 'perf-03-broker-killed.png') }); shotTaken = true }
    await page.waitForTimeout(250)
  }
  await done
  await page.waitForTimeout(5_000)
  const finalUI = await countValue(page)
  const end = kafka('kafkalet-e2e-kafka1', 'kafka-get-offsets.sh', '--topic', LIVE).split('\n').filter(Boolean).reduce((s, l) => s + Number(l.split(':')[2]), 0)
  // Longest window with no UI progress.
  let maxStall = 0, lastChange = 0, prev = -1
  for (const p of timeline) {
    if (p.n !== prev) { maxStall = Math.max(maxStall, p.t - lastChange); lastChange = p.t; prev = p.n }
  }
  const toasts = await page.locator('[data-sonner-toast]').allInnerTexts()
  await page.screenshot({ path: join(SHOTS, 'perf-04-after-broker-recovery.png') })
  results.brokerKill = {
    killedAtMs: killedAt, restartedAtMs: restartedAt, brokerLogEnd: end, uiFinalCount: finalUI,
    maxUiStallMs: maxStall, toastsShown: toasts, producer: prodOut.trim().split('\n').pop(),
  }
  await page.getByRole('button', { name: 'Stop session' }).click()
  kafka('kafkalet-e2e-kafka1', 'kafka-topics.sh', '--delete', '--topic', LIVE)
  expect(finalUI).toBe(end)
})
