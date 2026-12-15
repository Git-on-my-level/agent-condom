// Development-only generator. Amp distributes the directory plugin and its data.
import { mkdir, readdir } from 'node:fs/promises'
import { goVersion, prepareUpstream, root, run, upstreamCommit } from './upstream.ts'

if (run(['go', 'env', 'GOVERSION']).toString().trim() !== goVersion) throw new Error(`Build with ${goVersion} for reproducible WASM`)
const upstream = await prepareUpstream()
await mkdir(`${upstream}/cmd/amp-policy`, { recursive: true })
await Bun.write(`${upstream}/cmd/amp-policy/main.go`, Bun.file(new URL('go-core/main.go', import.meta.url)))
// The upstream renderer is portable. Its sibling process runners are not and
// are deliberately excluded, never reimplemented or invoked by the hostless core.
const excluded = (await readdir(`${upstream}/internal/judge`)).filter((file) => file.endsWith('.go') && file !== 'prompt.go')
const overlay = `${upstream}/amp-wasm-overlay.json`
await Bun.write(overlay, JSON.stringify({ Replace: Object.fromEntries(excluded.map((file) => [`${upstream}/internal/judge/${file}`, ''])) }))
const wasmPath = `${upstream}/amp-policy.wasm`
const env = { ...process.env, GOOS: 'wasip1', GOARCH: 'wasm', CGO_ENABLED: '0', GOTOOLCHAIN: 'local' }
run(['go', 'build', '-overlay', overlay, '-buildmode=c-shared', '-trimpath', '-ldflags=-s -w -buildid=', '-o', wasmPath, './cmd/amp-policy'], upstream, env)
const goRoot = run(['go', 'env', 'GOROOT']).toString().trim()
const notices = [`Go runtime (${goVersion})\n${await Bun.file(`${goRoot}/LICENSE`).text()}`]
const modules = new Set(run(['go', 'list', '-overlay', overlay, '-deps', '-f', '{{if .Module}}{{.Module.Path}}\t{{.Module.Dir}}{{end}}', './cmd/amp-policy'], upstream, env).toString().split('\n').filter(Boolean))
for (const entry of [...modules].sort()) {
	const [name, directory] = entry.split('\t')
	const license = ['LICENSE', 'COPYING'].find((file) => Bun.file(`${directory}/${file}`).size > 0)
	if (!license) throw new Error(`Missing bundled license for ${name}`)
	notices.push(`${name}\n${await Bun.file(`${directory}/${license}`).text()}`)
}
const wasm = await Bun.file(wasmPath).bytes()
const sha256 = new Bun.CryptoHasher('sha256').update(wasm).digest('hex')
const compressed = Buffer.from(Bun.gzipSync(wasm)).toString('base64')
const data = `// Generated from upstream ${upstreamCommit} with ${goVersion}; modified Amp bridge; do not edit.\n/* Bundled software notices:\n${notices.join('\n\n')}\n*/\nexport const corePin = ${JSON.stringify({ upstreamCommit, goVersion, sha256, wasmBytes: wasm.length })}\nexport const compressedWasm = ${JSON.stringify(compressed)}\n`
const generated = new URL('acdm/core-data.ts', import.meta.url)
const check = process.argv.includes('--check')
if (check && await Bun.file(generated).text() !== data) throw new Error('Go core drift: run bun contrib/amp/build.ts')
if (!check) await Bun.write(generated, data)
// Validate imports without shipping a giant single-file bundle: orb launchers
// pass single-file source through an environment variable with an OS size cap.
const result = await Bun.build({ entrypoints: [new URL('acdm/index.ts', import.meta.url).pathname], target: 'bun' })
if (!result.success) throw new Error(result.logs.join('\n'))
console.log(`${check ? 'PASS' : 'Generated'}: Go WASM ${sha256}, ${wasm.length} bytes; directory plugin is current`)
