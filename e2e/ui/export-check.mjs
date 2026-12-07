// Runs the app's REAL export code (frontend/src/shared/lib/exportMessages.ts)
// on stream payloads captured from the Go backend (e2e/results/tmp/stream-*.json,
// written by the backend suite) and saves the produced CSV/JSON for
// e2e/ui/verify-export.py to check.
//
// Only SaveTextFile — the Wails binding that opens the native save dialog — is
// stubbed, to capture the file content the user would get.
//
//   node e2e/ui/export-check.mjs
import { build } from '../../frontend/node_modules/esbuild/lib/main.js'
import { readFileSync, writeFileSync, readdirSync, mkdtempSync } from 'node:fs'
import { join, dirname } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { tmpdir } from 'node:os'

const here = dirname(fileURLToPath(import.meta.url))
const repo = join(here, '..', '..')
const tmp = join(repo, 'e2e', 'results', 'tmp')

const stub = {
  name: 'stub-wails-api',
  setup(b) {
    b.onResolve({ filter: /^@shared\/api$/ }, () => ({ path: 'stub', namespace: 'stub' }))
    b.onLoad({ filter: /.*/, namespace: 'stub' }, () => ({
      contents: 'export function SaveTextFile(name, content) { globalThis.__saved = { name, content }; return Promise.resolve() }',
      loader: 'js',
    }))
  },
}

const out = await build({
  entryPoints: [join(repo, 'frontend/src/shared/lib/exportMessages.ts')],
  bundle: true,
  format: 'esm',
  platform: 'node',
  write: false,
  plugins: [stub],
  logLevel: 'silent',
})
const modPath = join(mkdtempSync(join(tmpdir(), 'kafkalet-export-')), 'exportMessages.mjs')
writeFileSync(modPath, out.outputFiles[0].text)
const { exportAsCsv, exportAsJson } = await import(pathToFileURL(modPath).href)

const dumps = readdirSync(tmp).filter((f) => /^stream-.*\.json$/.test(f))
if (dumps.length === 0) {
  console.error('no stream dumps in', tmp, '- run the backend suite first')
  process.exit(1)
}
for (const f of dumps) {
  const messages = JSON.parse(readFileSync(join(tmp, f), 'utf8'))
  const base = f.replace(/^stream-/, '').replace(/\.json$/, '')
  await exportAsCsv(messages, base)
  writeFileSync(join(tmp, `export-${base}.csv`), globalThis.__saved.content)
  const csvName = globalThis.__saved.name
  await exportAsJson(messages, base)
  writeFileSync(join(tmp, `export-${base}.json`), globalThis.__saved.content)
  console.log(`${f}: ${messages.length} msgs -> export-${base}.csv/.json (suggested names ${csvName}, ${globalThis.__saved.name})`)
}
