import { describe, expect, test } from 'bun:test'
import plugin from './acdm.ts'

const ask = { question: 'Use blue in a fictional note?', recommendation: 'Use blue.', default: 'Hold; do nothing.' }

function tool() {
	const tools = []
	plugin({ registerTool: (definition) => tools.push(definition) })
	expect(tools.map(({ name }) => name)).toEqual(['acdm_ask_human'])
	return tools[0]
}

function context(confirm, signal = new AbortController().signal) {
	return { ui: { confirm }, thread: { id: 'T-test-thread' }, signal }
}

describe('hostless ask contract', () => {
	test('only an attributed affirmative human confirmation approves the exact ask', async () => {
		const output = await tool().execute(ask, context(async (dialog) => {
			expect(dialog.requireHuman).toBe(true)
			expect(dialog.endTurnOnDecline).toBe(true)
			expect(dialog.skipIfUnwatched).not.toBe(true)
			expect(dialog.message).toContain(JSON.stringify(ask, null, 2))
			dialog.onAnswered({ responder: { userID: 'user-human' } })
			return true
		}))
		expect(JSON.parse(output)).toEqual({ mode: 'hostless', status: 'approved', thread_id: 'T-test-thread', ask, approved_by: 'user-human' })
	})
	test('decline, unattributed confirmation and UI failure never approve', async () => {
		for (const confirm of [async () => false, async () => true, async (dialog) => {
			dialog.onAnswered({ responder: { userID: 'user-human' } })
			return false
		}]) {
			expect(JSON.parse(await tool().execute(ask, context(confirm))).status).toBe('held')
		}
		await expect(tool().execute(ask, context(async () => { throw new Error('UI unavailable') }))).rejects.toThrow('UI unavailable')
	})
	test('cancellation wins even after a human response', async () => {
		const controller = new AbortController()
		await expect(tool().execute(ask, context(async (dialog) => {
			dialog.onAnswered({ responder: { userID: 'user-human' } })
			controller.abort()
			return true
		}, controller.signal))).rejects.toThrow('cancelled')
		await expect(tool().execute(ask, context(async () => { throw new Error('must not open') }, controller.signal))).rejects.toThrow('cancelled')
	})
	test('caller-supplied approval fields and invalid packets cannot open a dialog', async () => {
		const ctx = context(async () => { throw new Error('must not open') })
		for (const input of [{ ...ask, approved: true }, { ...ask, approved_by: 'user-human' }, { ...ask, question: '' }, { ...ask, question: 'x'.repeat(8193) }]) {
			await expect(tool().execute(input, ctx)).rejects.not.toThrow('must not open')
		}
	})
})
