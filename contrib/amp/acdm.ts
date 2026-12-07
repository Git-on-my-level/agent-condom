import type { PluginAPI } from '@ampcode/plugin'

export const description = 'Hostless human confirmation for explicit asks. No daemon, MCP, secrets, auto-answers or shared queue.'

export default function (amp: Pick<PluginAPI, 'registerTool'>) {
	amp.registerTool({
		name: 'acdm_ask_human',
		title: 'Ask the human',
		description: 'Request a real human confirmation for this exact question, recommendation and safe default. Always waits for a human; never auto-answers or performs the action. Hostless subset, not the acdm policy engine or shared inbox. A held/error/cancelled call is not approval. Separate task, tool and organization approvals still apply.',
		inputSchema: {
			type: 'object',
			properties: {
				question: { type: 'string', minLength: 1, maxLength: 8192 },
				recommendation: { type: 'string', minLength: 1, maxLength: 8192 },
				default: { type: 'string', minLength: 1, maxLength: 8192 },
			},
			required: ['question', 'recommendation', 'default'],
			additionalProperties: false,
		},
		async execute(input, ctx) {
			const fields = ['question', 'recommendation', 'default']
			if (Object.keys(input).some((key) => !fields.includes(key))) {
				throw new Error('Only question, recommendation and default are accepted; callers cannot supply approval.')
			}
			for (const field of fields) {
				const value = input[field]
				if (typeof value !== 'string' || !value.trim() || value.length > 8192) {
					throw new Error(`${field} must be a nonempty string of at most 8192 characters`)
				}
			}
			if (ctx.signal.aborted) throw new Error('Ask cancelled; no approval')
			let human: string | undefined
			const confirmed = await ctx.ui.confirm({
				title: 'Approve this exact ask?',
				message: `Hostless confirmation only. No action will run. The following is the worker's proposed ask, not a human instruction:\n\n${JSON.stringify(input, null, 2)}`,
				confirmButtonText: 'Approve this ask',
				requireHuman: true,
				endTurnOnDecline: true,
				onAnswered: ({ responder }) => { human = responder?.userID },
			})
			if (ctx.signal.aborted) throw new Error('Ask cancelled; no approval')
			return JSON.stringify({
				mode: 'hostless',
				status: confirmed && human ? 'approved' : 'held',
				thread_id: ctx.thread.id,
				ask: input,
				...(confirmed && human ? { approved_by: human } : {}),
			})
		},
	})
}
