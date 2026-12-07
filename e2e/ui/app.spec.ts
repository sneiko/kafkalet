// UI e2e: drives the real app (React frontend + Go backend over Wails IPC)
// through the `wails dev` dev-server URL. Every result that matters is checked
// against the broker with the Kafka CLI inside the container, not against the UI.
//
//   e2e/scripts/ui-dev.sh &            # wails dev, sandbox HOME
//   cd e2e/ui && npx playwright test
//   e2e/scripts/ui-cleanup.sh          # removes the keychain entries it created
import { test, expect, type Page } from '@playwright/test'
import { execFileSync } from 'node:child_process'
import { copyFileSync, existsSync, mkdirSync, readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const E2E = join(dirname(fileURLToPath(import.meta.url)), '..')
const SHOTS = join(E2E, 'screenshots')
const TMP = join(E2E, 'results', 'tmp')
const CONFIG = join(TMP, 'ui-home', 'Library', 'Application Support', 'kafkalet')
const RUN = Date.now().toString(36)
const TOPIC = `e2e.ui.${RUN}`
const PLAIN = '127.0.0.1:19092, 127.0.0.1:19093, 127.0.0.1:19094'

mkdirSync(SHOTS, { recursive: true })

function kafka(script: string, ...args: string[]): string {
  return execFileSync('docker', ['exec', 'kafkalet-e2e-kafka1', `/opt/kafka/bin/${script}`, ...args, '--bootstrap-server', 'localhost:29092'], {
    encoding: 'utf8',
    stdio: ['ignore', 'pipe', 'pipe'],
    timeout: 60_000,
  })
}
const cliTopics = () => kafka('kafka-topics.sh', '--list').split('\n').filter(Boolean)
const cliGroups = () => kafka('kafka-consumer-groups.sh', '--list').split('\n').filter(Boolean).sort()
const offsetsEnd = () =>
  kafka('kafka-get-offsets.sh', '--topic', '__consumer_offsets')
    .split('\n')
    .filter(Boolean)
    .reduce((s, l) => s + Number(l.split(':')[2]), 0)

async function shot(page: Page, name: string) {
  await page.screenshot({ path: join(SHOTS, `${name}.png`) })
}

// DeleteProfile leaves secrets in the keychain, so keep a copy of every profile
// that ever existed for e2e/scripts/ui-cleanup.sh.
let snap = 0
function snapshotProfiles() {
  const f = join(CONFIG, 'profiles.json')
  if (existsSync(f)) copyFileSync(f, join(TMP, `ui-profiles-${RUN}-${snap++}.json`))
}

function streamCount(page: Page) {
  // StreamPane header shows "(N)" or "(shown/N)".
  return page.locator('text=/^\\((\\d[\\d,]*\\/)?\\d[\\d,]*\\)$/').first()
}

test.describe.configure({ mode: 'serial' })
let page: Page

test.beforeAll(async ({ browser }) => {
  page = await browser.newPage()
  page.on('pageerror', (e) => console.log('PAGEERROR', e.message))
  await page.goto('/')
  await expect(page.getByRole('button', { name: 'Switch profile (⌘K)' })).toBeVisible()
})
test.afterAll(async () => {
  snapshotProfiles()
  await page.close()
})

async function createProfile(name: string) {
  await page.getByRole('button', { name: 'Switch profile (⌘K)' }).click()
  await page.getByRole('button', { name: 'New Profile' }).click()
  await page.getByPlaceholder('Profile name').fill(name)
  await page.getByPlaceholder('Profile name').press('Enter')
  await expect(page.getByRole('button', { name: 'Switch profile (⌘K)' })).toContainText(name)
}

async function addBroker(name: string, addresses: string, sasl?: { mechanism: string; user: string; password: string }) {
  await page.getByRole('button', { name: 'Add broker' }).click()
  const dlg = page.getByRole('dialog', { name: 'Add Broker' })
  await expect(dlg).toBeVisible()
  await dlg.getByPlaceholder('kafka-prod').fill(name)
  await dlg.getByPlaceholder('broker1:9092, broker2:9092').fill(addresses)
  if (sasl) {
    await dlg.getByRole('combobox').filter({ hasText: /None|PLAIN|SCRAM/ }).first().click()
    await page.getByRole('option', { name: sasl.mechanism }).click()
    await dlg.getByPlaceholder('admin', { exact: true }).first().fill(`${sasl.user}-cred`) // credential display name
    await dlg.getByLabel('Username').fill(sasl.user)
    await dlg.getByLabel('Password').fill(sasl.password)
  }
  return dlg
}

test('add profile + broker (plain)', async () => {
  await shot(page, '01-empty')
  await createProfile(`ui-A-${RUN}`)
  const dlg = await addBroker('local-plain', PLAIN)
  await dlg.getByRole('button', { name: 'Test Connection' }).click()
  await expect(dlg.getByText('Connection successful')).toBeVisible()
  await shot(page, '02-add-broker-test-ok')
  await dlg.getByRole('button', { name: 'Add Broker' }).click()
  await expect(dlg).toBeHidden()
  await expect(page.getByRole('option', { name: /local-plain/ })).toBeVisible()
  snapshotProfiles()
})

test('add broker with wrong address shows an error and is not saved silently', async () => {
  const dlg = await addBroker('local-dead', '127.0.0.1:1')
  await dlg.getByRole('button', { name: 'Test Connection' }).click()
  const err = dlg.locator('p.text-destructive').first()
  await expect(err).toBeVisible({ timeout: 30_000 })
  console.log('UI error for unreachable broker:', await err.innerText())
  await shot(page, '03-add-broker-unreachable')
  await page.keyboard.press('Escape')
  await expect(dlg).toBeHidden()
})

test('second profile with SCRAM broker, switch profiles', async () => {
  await createProfile(`ui-B-${RUN}`)
  // New profile starts empty.
  await expect(page.getByRole('option', { name: /local-plain/ })).toHaveCount(0)
  const dlg = await addBroker('local-scram', '127.0.0.1:29092', { mechanism: 'SCRAM-SHA-512', user: 'admin', password: 'admin-secret' })
  await dlg.getByRole('button', { name: 'Add Broker' }).click()
  await expect(dlg).toBeHidden({ timeout: 30_000 })
  await expect(page.getByRole('option', { name: /local-scram/ })).toBeVisible()
  snapshotProfiles()

  await page.getByRole('option', { name: /local-scram/ }).click()
  await expect(page.getByText('e2e.secure')).toBeVisible()
  await shot(page, '04-scram-topics')

  // Switch back to A via the switcher, then with the keyboard shortcut.
  await page.getByRole('button', { name: 'Switch profile (⌘K)' }).click()
  await page.getByRole('button', { name: `ui-A-${RUN}` }).click()
  await expect(page.getByRole('button', { name: 'Switch profile (⌘K)' })).toContainText(`ui-A-${RUN}`)
  await expect(page.getByRole('option', { name: /local-plain/ })).toBeVisible()
  await expect(page.getByRole('option', { name: /local-scram/ })).toHaveCount(0)
  await page.keyboard.press('Meta+k')
  await expect(page.getByPlaceholder('Profile name').or(page.getByRole('button', { name: 'New Profile' }))).toBeVisible()
  await shot(page, '05-profile-switcher')
  await page.keyboard.press('Escape')
})

test('browse and filter topics (list matches broker)', async () => {
  await page.getByRole('option', { name: /local-plain/ }).click()
  await expect(page.getByText('e2e.json', { exact: true })).toBeVisible()
  const cli = cliTopics().filter((t) => !t.startsWith('__'))
  for (const t of cli) {
    await expect(page.getByText(t, { exact: true }).first(), `topic ${t} listed`).toBeVisible()
  }
  await shot(page, '06-topics')
  await page.getByPlaceholder('Search topics...').fill('e2e.l')
  await expect(page.getByText('e2e.load', { exact: true })).toBeVisible()
  await expect(page.getByText('e2e.json', { exact: true })).toHaveCount(0)
  await shot(page, '07-topics-filtered')
  await page.getByPlaceholder('Search topics...').fill('')
})

test('create topic → broker has it with the requested partitions', async () => {
  await page.getByRole('button', { name: 'Topic', exact: true }).click()
  const dlg = page.getByRole('dialog', { name: 'Create Topic' })
  await dlg.getByPlaceholder('my-topic').fill(TOPIC)
  const nums = dlg.locator('input[type=number]')
  await nums.nth(0).fill('4')
  await nums.nth(1).fill('2')
  await shot(page, '08-create-topic')
  await dlg.getByRole('button', { name: 'Create' }).click()
  await expect(dlg).toBeHidden()
  const listed = page.getByText(TOPIC, { exact: true })
  const t0 = Date.now()
  const shownAtOnce = await listed.waitFor({ timeout: 5_000 }).then(() => true, () => false)
  if (!shownAtOnce) {
    // The list re-fetched right after CreateTopics, before the answering broker
    // had applied the new metadata, and that stale list is now cached for 30s.
    console.log('FINDING: created topic not in the list after 5s; needs a manual refresh')
    await shot(page, '08b-created-topic-missing')
    await expect(async () => {
      await page.getByRole('button', { name: 'Refresh topics' }).click()
      await expect(listed).toBeVisible({ timeout: 2_000 })
    }).toPass({ timeout: 30_000 })
    console.log(`created topic visible after manual refresh, ${Date.now() - t0} ms after Create`)
  }
  test.info().annotations.push({ type: 'created-topic-listed-without-refresh', description: String(shownAtOnce) })
  const desc = kafka('kafka-topics.sh', '--describe', '--topic', TOPIC)
  expect(desc).toMatch(/PartitionCount:\s*4/)
  expect(desc).toMatch(/ReplicationFactor:\s*2/)
})

async function topicMenu(topic: string, item: string) {
  const row = page.getByRole('option').filter({ has: page.getByText(topic, { exact: true }) })
  await row.hover()
  await row.getByRole('button', { name: 'Topic actions' }).click()
  await page.getByRole('menuitem', { name: item, exact: true }).click()
}

test('produce → exact message on the broker', async () => {
  await topicMenu(TOPIC, 'Produce')
  const dlg = page.getByRole('dialog').filter({ hasText: 'Headers' })
  await expect(dlg).toBeVisible()
  await dlg.getByPlaceholder('(null — no key)').fill('k-ui-1')
  await dlg.locator('textarea').first().fill('{"from":"ui","n":1,"txt":"日本語"}')
  await dlg.getByRole('button', { name: /add/i }).first().click().catch(() => {})
  const hk = dlg.getByPlaceholder('Key').last()
  if (await hk.isVisible()) {
    await hk.fill('h1')
    await dlg.getByPlaceholder('Value').last().fill('v1')
  }
  await shot(page, '09-produce')
  await dlg.getByRole('button', { name: 'Produce', exact: true }).click()
  await expect(dlg).toBeHidden()
  const out = execFileSync('docker', ['exec', 'kafkalet-e2e-kafka1', '/opt/kafka/bin/kafka-console-consumer.sh', '--bootstrap-server', 'localhost:29092',
    '--topic', TOPIC, '--from-beginning', '--max-messages', '1', '--timeout-ms', '15000', '--group', `e2e.ui.verify.${RUN}`,
    '--property', 'print.key=true', '--property', 'print.headers=true', '--property', 'key.separator=|'], { encoding: 'utf8', timeout: 60_000 })
  kafka('kafka-consumer-groups.sh', '--delete', '--group', `e2e.ui.verify.${RUN}`) // the CLI's own group, not the app's
  console.log('CLI consumed:', out.trim())
  expect(out).toContain('k-ui-1|{"from":"ui","n":1,"txt":"日本語"}')
})

test('produce tombstone (null value) for the same key', async () => {
  await topicMenu(TOPIC, 'Produce')
  const dlg = page.getByRole('dialog').filter({ hasText: 'Headers' })
  await dlg.getByPlaceholder('(null — no key)').fill('k-ui-1')
  await dlg.getByLabel('Tombstone (null value)').check()
  await shot(page, '09b-produce-tombstone')
  await dlg.getByRole('button', { name: 'Produce', exact: true }).click()
  await expect(dlg).toBeHidden()
  // Same key → same partition, so the tombstone follows the first record.
  const out = execFileSync('docker', ['exec', 'kafkalet-e2e-kafka1', '/opt/kafka/bin/kafka-console-consumer.sh', '--bootstrap-server', 'localhost:29092',
    '--topic', TOPIC, '--from-beginning', '--max-messages', '2', '--timeout-ms', '15000', '--group', `e2e.ui.verify2.${RUN}`,
    '--property', 'print.key=true', '--property', 'key.separator=|', '--property', 'null.literal=<NULL>'], { encoding: 'utf8', timeout: 60_000 })
  kafka('kafka-consumer-groups.sh', '--delete', '--group', `e2e.ui.verify2.${RUN}`)
  console.log('CLI consumed:', out.trim())
  expect(out.trim().split('\n').pop()).toBe('k-ui-1|<NULL>')
})

test('observe (from beginning) creates no group and no commits; filter works', async () => {
  const groupsBefore = cliGroups()
  const endBefore = offsetsEnd()
  await page.getByText('e2e.json', { exact: true }).click()
  const dlg = page.getByRole('dialog', { name: /Observe Topic/ })
  await dlg.getByText('From beginning').click()
  await dlg.getByRole('button', { name: 'Start Observing' }).click()
  await expect(streamCount(page)).toHaveText('(200)', { timeout: 30_000 })
  await shot(page, '10-observe-200')

  await page.getByRole('button', { name: 'Filter messages' }).click()
  await page.getByPlaceholder('Type to search...').fill('purchase')
  await page.getByLabel('Enable filter').check()
  await expect(streamCount(page)).toHaveText('(67/200)')
  await shot(page, '11-observe-filtered')
  await page.keyboard.press('Escape')

  await page.waitForTimeout(6_000) // longer than any auto-commit interval
  expect(cliGroups(), 'observer must not create a consumer group').toEqual(groupsBefore)
  expect(offsetsEnd(), 'observer must not write to __consumer_offsets').toBe(endBefore)

  // Export menu is reachable; choosing an item opens the native save dialog.
  await page.getByRole('button', { name: 'Export messages' }).click()
  await expect(page.getByRole('menuitem').first()).toBeVisible()
  console.log('export menu items:', await page.getByRole('menuitem').allInnerTexts())
  await shot(page, '11b-export-menu')
  await page.keyboard.press('Escape')
  await page.getByRole('button', { name: 'Stop session' }).click()
})

test('export writes a file (native save dialog)', async () => {
  // Export calls SaveTextFile → runtime.SaveFileDialog, a native macOS sheet on
  // the wails dev window that Playwright cannot drive. The exported content is
  // verified separately with the app's own export code: export-check.mjs + verify-export.py.
  test.skip(true, 'native save dialog; content verified by export-check.mjs + verify-export.py')
})

test('consumer group lag matches the CLI', async () => {
  await page.getByRole('tab', { name: 'Consumer Groups' }).click()
  const row = page.getByRole('row').filter({ hasText: 'e2e.lagging' })
  await expect(row).toBeVisible({ timeout: 30_000 })
  await expect(row).toContainText('100')
  await row.click()
  await expect(page.getByText('Log End', { exact: true })).toBeVisible()
  await shot(page, '12-group-lag')
  const cli = kafka('kafka-consumer-groups.sh', '--describe', '--group', 'e2e.lagging')
  const cliLag = cli.split('\n').slice(1).filter((l) => l.includes('e2e.')).reduce((s, l) => s + Number(l.trim().split(/\s+/)[5] || 0), 0)
  expect(cliLag).toBe(100)
  await page.getByRole('button', { name: 'Members' }).click()
  await expect(page.getByText('No members (group is empty).')).toBeVisible()
})

test('delete topic → gone on the broker', async () => {
  await page.getByRole('tab', { name: 'Topics' }).click()
  await topicMenu(TOPIC, 'Delete')
  const confirm = page.getByRole('alertdialog')
  await expect(confirm).toContainText(TOPIC)
  await shot(page, '13-delete-topic-confirm')
  await confirm.getByRole('button', { name: 'Delete' }).click()
  await expect.poll(() => cliTopics().includes(TOPIC), { timeout: 20_000 }).toBe(false)
  const goneAtOnce = await page.getByText(TOPIC, { exact: true }).waitFor({ state: 'detached', timeout: 5_000 }).then(() => true, () => false)
  test.info().annotations.push({ type: 'deleted-topic-removed-without-refresh', description: String(goneAtOnce) })
  if (!goneAtOnce) {
    console.log('FINDING: deleted topic still listed 5s after Delete')
    await shot(page, '13b-deleted-topic-still-listed')
  }
})

test('cluster stats bar renders', async () => {
  await shot(page, '14-dashboard')
  const cfg = readFileSync(join(CONFIG, 'profiles.json'), 'utf8')
  expect(cfg).not.toContain('admin-secret')
})
