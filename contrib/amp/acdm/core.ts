// Supporting module in the distributed Amp directory plugin.
import { compressedWasm, corePin } from './core-data.ts'
import type { Ask, Judge } from './policy.ts'

export { corePin }
export interface CoreResult {
	analysis: { classes: string[]; missing: string[]; blocking_sure: boolean; deadline_soon: boolean; default_holds: boolean; p0: boolean }
	judgment: Omit<Judge, 'classes_removed'> & { urgency: string; guard?: string; source: string; topic: string; classes_removed?: string[] }
	classes: { name: string; description?: string; requirements?: string[] }[]
	thresholds: { class: string; recurring_per_day?: number; one_time?: number }[]
	prompt: string
}

let instance: WebAssembly.Instance | undefined

function core() {
	if (instance) return instance
	const wasm = Bun.gunzipSync(Buffer.from(compressedWasm, 'base64'))
	if (new Bun.CryptoHasher('sha256').update(wasm).digest('hex') !== corePin.sha256) throw new Error('Go core checksum mismatch; hold')
	const module = new WebAssembly.Module(wasm)
	let memory: WebAssembly.Memory
	const view = () => new DataView(memory.buffer)
	const empty = (count: number, size: number) => { view().setUint32(count, 0, true); view().setUint32(size, 0, true); return 0 }
	const wasi: Record<string, WebAssembly.ImportValue> = {}
	for (const entry of WebAssembly.Module.imports(module)) {
		if (entry.module !== 'wasi_snapshot_preview1' || entry.kind !== 'function') throw new Error('Unexpected Go core import; hold')
		// No preopened files, sockets, environment or process capabilities.
		wasi[entry.name] = () => 8 // WASI EBADF
	}
	Object.assign(wasi, {
		args_sizes_get: empty, environ_sizes_get: empty,
		args_get: () => 0, environ_get: () => 0, sched_yield: () => 0,
		clock_time_get: (id: number, _precision: bigint, output: number) => { view().setBigUint64(output, id === 0 ? BigInt(Date.now()) * 1_000_000n : BigInt(Math.floor(performance.now() * 1_000_000)), true); return 0 },
		random_get: (pointer: number, size: number) => {
			for (let offset = 0; offset < size; offset += 65536) crypto.getRandomValues(new Uint8Array(memory.buffer, pointer + offset, Math.min(65536, size - offset)))
			return 0
		},
		proc_exit: (code: number) => { throw new Error(`Go core exited (${code}); hold`) },
	})
	const loaded = new WebAssembly.Instance(module, { wasi_snapshot_preview1: wasi })
	if (!(loaded.exports.memory instanceof WebAssembly.Memory) || typeof loaded.exports._initialize !== 'function') throw new Error('Invalid Go core ABI; hold')
	memory = loaded.exports.memory
	loaded.exports._initialize()
	instance = loaded
	return loaded
}

export function evaluate(ask: Partial<Ask>, policy: string, raw?: Judge, bypass = false, now = new Date().toISOString()): CoreResult {
	const { consequence, ...envelope } = ask
	const bytes = new TextEncoder().encode(JSON.stringify({ policy, envelope: { ...envelope, project: 'amp-hostless' }, raw, bypass, now }))
	const { memory, allocate, evaluate: invoke } = core().exports
	if (!(memory instanceof WebAssembly.Memory) || typeof allocate !== 'function' || typeof invoke !== 'function') throw new Error('Invalid Go core ABI; hold')
	const pointer = allocate(bytes.length)
	if (typeof pointer !== 'number' || pointer === 0) throw new Error('Go core request too large; hold')
	new Uint8Array(memory.buffer, pointer, bytes.length).set(bytes)
	const packed = invoke()
	if (typeof packed !== 'bigint') throw new Error('Invalid Go core response; hold')
	const output = new Uint8Array(memory.buffer, Number(packed >> 32n), Number(packed & 0xffffffffn)).slice()
	const result = JSON.parse(new TextDecoder().decode(output))
	if (result.error) throw new Error(result.error)
	result.judgment.classes ??= []
	result.judgment.missing ??= []
	return result
}
