// Build/test only. Never imported by the installed plugin.
import { mkdir } from 'node:fs/promises'
import { resolve } from 'node:path'

export const upstreamCommit = '621bb2c8b9e3a0b1e37b49a5dc17c24812565fdc'
export const goVersion = 'go1.27.4'
export const root = new URL('../../', import.meta.url).pathname
export const upstreamDirectory = resolve(root, '../.amp/in/orb-backup', `acdm-upstream-${upstreamCommit}`)

export function run(command: string[], cwd = root, env = process.env, stdin?: Uint8Array) {
	const result = Bun.spawnSync(command, { cwd, env, stdin })
	if (result.exitCode !== 0) throw new Error(`${command.join(' ')}: ${result.stderr.toString()}`)
	return result.stdout
}

export async function prepareUpstream() {
	if (await Bun.file(`${upstreamDirectory}/.source-pin`).text().catch(() => '') !== upstreamCommit) {
		const present = Bun.spawnSync(['git', 'cat-file', '-e', `${upstreamCommit}^{commit}`], { cwd: root })
		if (present.exitCode !== 0) run(['git', 'fetch', '--depth=1', 'https://github.com/Git-on-my-level/agent-condom.git', upstreamCommit])
		await mkdir(upstreamDirectory, { recursive: true })
		run(['tar', '-x', '-C', upstreamDirectory], root, process.env, run(['git', 'archive', upstreamCommit]))
		await Bun.write(`${upstreamDirectory}/.source-pin`, upstreamCommit)
	}
	return upstreamDirectory
}
