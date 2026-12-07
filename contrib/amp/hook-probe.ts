// Development-only real-executor probe. Never import into Personal Plugins.
import type { PluginAPI, ThreadID } from '@ampcode/plugin'

export const description = 'Disposable exact-command hook probe; no approvals or actions'
export default function (amp: PluginAPI) {
	const states = new Map<ThreadID, { enabled: boolean; seen: string[] }>()
	amp.on('tool.call', (event) => {
		const state = states.get(event.thread.id)
		if (!state?.enabled) return { action: 'allow' }
		state.seen.push(event.tool)
		if (event.tool === 'shell_command' && event.input.command === "printf 'acdm-hook-probe\\n'") return { action: 'reject-and-continue', message: 'ACDM_PROBE_REJECT: exact harmless test command blocked; continue with control. No approval requested.' }
		return { action: 'allow' }
	})
	amp.registerTool({
		name: 'acdm_hook_probe', title: 'Disposable hook probe', description: 'Enable/status/stop this thread-local no-dialog hook experiment. Returns tool names only; no inputs or approval authority.',
		inputSchema: { type: 'object', properties: { action: { type: 'string', enum: ['enable', 'status', 'stop'] } }, required: ['action'], additionalProperties: false },
		execute(input, ctx) {
			if (input.action === 'enable') states.set(ctx.thread.id, { enabled: true, seen: [] })
			const state = states.get(ctx.thread.id)
			if (input.action === 'stop' && state) state.enabled = false
			return JSON.stringify(state ?? { enabled: false, seen: [] })
		},
	})
}
