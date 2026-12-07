import { describe, expect, test } from 'bun:test'
import plugin from './acdm.ts'

const ask = { question: 'Use blue in a fictional note?', recommendation: 'Use blue.', default: 'Hold; do nothing.', consequence: 'Reversible color choice; no real note or action.' }
const auto = { outcome: 'auto_answer', classes: [], missing: [], decision: 'Use blue for this reversible note.' }

function harness({ confirm = async () => { throw new Error('unexpected human dialog') }, generate = async () => auto } = {}) {
	const tools = new Map(), commands = new Map(), events = new Map(), dialogs = [], notifications = [], messages = [], judges = []
	let dispose
	plugin({
		registerTool: (definition) => tools.set(definition.name, definition),
		registerCommand: (id, options, handler) => commands.set(id, { options, handler }),
		on: (name, handler) => events.set(name, handler),
		onDispose: (handler) => { dispose = handler },
		ai: { generate: async (request) => { judges.push(request); return generate(request) } },
	})
	const controller = new AbortController()
	const context = (id = 'T-test-thread') => ({ thread: { id, appendUserMessage: async (message) => messages.push(message) }, signal: controller.signal, ui: { confirm: async (dialog) => { dialogs.push(dialog); return confirm(dialog) }, notify: async (text) => notifications.push(text) } })
	const call = async (name, input, id) => JSON.parse(await tools.get(name).execute(input, context(id)))
	return { call, context, commands, events, dialogs, notifications, messages, judges, controller, dispose: () => dispose() }
}

describe('opt-in hostless routing', () => {
	test('load, ordinary turns and disabled calls are silent; controls are thread-scoped', async () => {
		const h = harness()
		expect([...h.commands.keys()]).toEqual(['acdm.enable', 'acdm.status', 'acdm.stop'])
		expect(h.events.has('tool.call')).toBe(false)
		expect(await h.events.get('agent.start')({ thread: { id: 'T-test-thread' } })).toBeUndefined()
		await h.events.get('agent.end')({ thread: { id: 'T-test-thread' }, status: 'done' })
		expect((await h.call('acdm_control', { action: 'status' })).enabled).toBe(false)
		expect((await h.call('acdm_ask_human', ask)).status).toBe('disabled')
		await h.call('acdm_control', { action: 'enable' })
		expect((await h.call('acdm_control', { action: 'status' }, 'T-other-thread')).enabled).toBe(false)
		await h.call('acdm_control', { action: 'stop' })
		expect((await h.call('acdm_ask', ask)).status).toBe('disabled')
		expect([h.dialogs.length, h.notifications.length, h.messages.length, h.judges.length]).toEqual([0, 0, 0, 0])
	})
	test('enabled turns get quiet advisory guidance, never cross-thread activation or restored consent', async () => {
		const h = harness()
		await h.call('acdm_control', { action: 'enable', policy: 'swe-ops' })
		expect(await h.events.get('agent.start')({ thread: { id: 'T-test-thread' } })).toMatchObject({ message: { display: false, content: expect.stringContaining('builtin:swe-ops') } })
		expect(await h.events.get('agent.start')({ thread: { id: 'T-other-thread' } })).toBeUndefined()
		await h.call('acdm_control', { action: 'stop' })
		expect(await h.events.get('agent.start')({ thread: { id: 'T-test-thread' } })).toBeUndefined()
		expect([h.dialogs.length, h.notifications.length, h.messages.length, h.judges.length]).toEqual([0, 0, 0, 0])
	})
	test('palette enable appends guidance once; status/stop notify only on explicit command', async () => {
		const h = harness()
		await h.commands.get('acdm.enable').handler(h.context())
		expect(h.messages).toHaveLength(1)
		expect(h.messages[0].content).toContain('not for ordinary tool calls')
		await h.commands.get('acdm.status').handler(h.context())
		await h.commands.get('acdm.stop').handler(h.context())
		expect(h.notifications).toHaveLength(2)
		expect(h.dialogs).toHaveLength(0)
	})
	test('routine decisions are quiet advisory answers; repeats cannot cause another judgment or approval', async () => {
		const h = harness()
		await h.call('acdm_control', { action: 'enable' })
		const first = await h.call('acdm_ask', ask)
		expect(first).toMatchObject({ status: 'auto_answered', decision: auto.decision, human_approval: false, action_performed: false })
		for (let i = 0; i < 20; i++) expect(await h.call('acdm_ask', ask)).toMatchObject({ status: 'held', duplicate: true, human_approval: false })
		expect(h.judges).toHaveLength(1)
		expect(h.dialogs).toHaveLength(0)
	})
	test('incomplete packets and reserved-class prerequisites bounce without AI or dialogs', async () => {
		const h = harness()
		await h.call('acdm_control', { action: 'enable', policy: 'swe-ops' })
		expect(await h.call('acdm_ask', { question: 'Grant service-account access?' })).toMatchObject({ status: 'bounced', missing: ['recommendation', 'default', 'consequence'] })
		const result = await h.call('acdm_ask', { ...ask, question: 'Grant service-account access?' })
		expect(result.status).toBe('bounced')
		expect(result.missing).toContain('the exact command that makes the access change')
		expect(result.missing).toContain('a test showing what stays denied')
		expect([h.judges.length, h.dialogs.length]).toEqual([0, 0])
	})
	test('judge failure, invalid output and classless uncertainty hold quietly, never approve', async () => {
		for (const generate of [async () => { throw new Error('unavailable') }, async () => ({}), async () => ({ ...auto, outcome: 'escalate' }), async () => ({ ...auto, classes: ['unknown'] }), async () => ({ ...auto, decision: '' })]) {
			const h = harness({ generate })
			await h.call('acdm_control', { action: 'enable' })
			expect(await h.call('acdm_ask', ask)).toMatchObject({ status: 'held', human_approval: false })
			expect(h.dialogs).toHaveLength(0)
		}
	})
	test('native judge can add a reserved class but not bypass its completeness floor', async () => {
		const h = harness({ generate: async () => ({ ...auto, classes: ['access'] }) })
		await h.call('acdm_control', { action: 'enable', policy: 'swe-ops' })
		expect(await h.call('acdm_ask', ask)).toMatchObject({ status: 'bounced', classes: ['access'] })
		expect(h.dialogs).toHaveLength(0)
	})
	test('structured evidence and subject links reach the real prerequisite floor quietly', async () => {
		const h = harness()
		await h.call('acdm_control', { action: 'enable', policy: 'swe-ops' })
		const packet = { ...ask, question: 'Grant repository write access as described in the material?', subject: { key: 'fixture', url: 'https://example.com/review/42' }, evidence: { command: ['gh api repos/example/demo/rulesets'], deny_test: false } }
		const first = await h.call('acdm_ask', packet)
		expect(first).toMatchObject({ status: 'bounced', classes: ['access'], missing: ['a test showing what stays denied'], human_approval: false })
		expect(await h.call('acdm_ask', packet)).toMatchObject({ status: 'held', duplicate: true })
		expect(await h.call('acdm_ask', { ...packet, subject: { url: 'https://example.com/review/43' }, evidence: { ...packet.evidence, links: [] } })).toMatchObject({ status: 'bounced', missing: ['inline concrete facts and direct clickable links (do not point vaguely at linked material)', 'a test showing what stays denied'] })
		expect([h.dialogs.length, h.judges.length]).toEqual([0, 0])
	})
	test('structured evidence key order deduplicates but changed subject or evidence never reuses approval', async () => {
		const h = harness()
		await h.call('acdm_control', { action: 'enable', policy: 'swe-ops' })
		const packet = { ...ask, question: 'Grant repository write access?', idempotency_key: 'structured', subject: { key: 'fixture', url: 'https://example.com/42' }, evidence: { command: { z: 'No real command.', a: 'Routing sample.' }, deny_test: false } }
		expect((await h.call('acdm_ask', packet)).status).toBe('bounced')
		expect(await h.call('acdm_ask', { ...packet, evidence: { deny_test: false, command: { a: 'Routing sample.', z: 'No real command.' } } })).toMatchObject({ status: 'held', duplicate: true })
		expect((await h.call('acdm_ask', { ...packet, subject: { ...packet.subject, url: 'https://example.com/43' } })).reason).toContain('conflict')
		expect((await h.call('acdm_ask', { ...packet, evidence: { ...packet.evidence, deny_test: null } })).reason).toContain('conflict')
		expect([h.dialogs.length, h.judges.length]).toEqual([0, 0])
	})
})

describe('noninterrupting human-gate and repetition tests', () => {
	test('one native card per exact pending action; changed idempotency content conflicts and no approval is reused', async () => {
		let resolve, options
		const h = harness({ confirm: (dialog) => { options = dialog; return new Promise((done) => { resolve = done }) } })
		await h.call('acdm_control', { action: 'enable' })
		const packet = { ...ask, idempotency_key: 'action-1' }
		const first = h.call('acdm_ask_human', packet)
		for (let i = 0; i < 20; i++) expect(await h.call('acdm_ask_human', packet)).toMatchObject({ status: 'pending', duplicate: true, human_approval: false })
		expect((await h.call('acdm_ask_human', { ...packet, consequence: 'Changed blast radius' })).reason).toContain('conflict')
		expect(h.dialogs).toHaveLength(1)
		expect(options).toMatchObject({ title: 'Decision needed', requireHuman: true, endTurnOnDecline: true, confirmButtonText: 'Approve recommendation' })
		expect(options.skipIfUnwatched).not.toBe(true)
		expect(options.fields.map(({ label }) => label)).toEqual(['Question', 'Recommendation', 'Consequence', 'If declined'])
		expect(options.fields.every(({ readOnly }) => readOnly)).toBe(true)
		expect(options.fields[3].value).toContain('Hold; do not perform the action.')
		expect(options.message).not.toContain('"question":')
		options.onAnswered({ responder: { userID: 'user-test-human' } })
		resolve({})
		expect(await first).toMatchObject({ status: 'approved', approved_by: 'user-test-human', ask: { question: ask.question } })
		expect(await h.call('acdm_ask_human', packet)).toMatchObject({ status: 'held', duplicate: true, human_approval: false })
		expect(h.judges).toHaveLength(0)
	})
	test('changed actions require their own confirmation; distinct concurrent cards do not pile up', async () => {
		let resolve
		const h = harness({ confirm: () => new Promise((done) => { resolve = done }) })
		await h.call('acdm_control', { action: 'enable' })
		const first = h.call('acdm_ask_human', ask)
		expect(await h.call('acdm_ask_human', { ...ask, question: 'Different action?' })).toMatchObject({ status: 'held', human_approval: false })
		expect(h.dialogs).toHaveLength(1)
		resolve(undefined)
		expect((await first).status).toBe('held')
		const changed = h.call('acdm_ask_human', { ...ask, consequence: 'Changed consequence' })
		expect(h.dialogs).toHaveLength(2)
		resolve(undefined)
		expect((await changed).status).toBe('held')
	})
	test('mandatory gate kinds bypass AI regardless of a routine-looking question', async () => {
		for (const kind of ['human_gate', 'ui_approval']) {
			const h = harness({ confirm: async () => undefined })
			await h.call('acdm_control', { action: 'enable' })
			expect((await h.call('acdm_ask', { ...ask, kind })).status).toBe('held')
			expect(h.dialogs).toHaveLength(1)
			expect(h.judges).toHaveLength(0)
		}
	})
	test('policy-reserved complete requests surface even without an AI judge', async () => {
		const h = harness({ confirm: async () => undefined })
		await h.call('acdm_control', { action: 'enable' })
		expect((await h.call('acdm_ask', { ...ask, question: 'Delete a fictional database?' })).status).toBe('held')
		expect(h.dialogs[0].message).toContain('destructive')
		expect(h.judges).toHaveLength(0)
	})
	test('decline, no attribution, UI failure, stop, cancellation and disposal cannot approve', async () => {
		for (const behavior of ['decline', 'false', 'unattributed', 'failure', 'stop', 'cancel', 'dispose']) {
			let h
			h = harness({ confirm: async (dialog) => {
				if (behavior === 'failure') throw new Error('no UI')
				if (behavior !== 'unattributed') dialog.onAnswered({ responder: { userID: 'user-test-human' } })
				if (behavior === 'stop') await h.call('acdm_control', { action: 'stop' })
				if (behavior === 'cancel') h.controller.abort()
				if (behavior === 'dispose') h.dispose()
				return behavior === 'decline' ? undefined : behavior === 'false' ? false : {}
			} })
			await h.call('acdm_control', { action: 'enable' })
			expect(await h.call('acdm_ask_human', ask)).toMatchObject({ status: 'held', human_approval: false })
		}
	})
	test('cancelled agent turns stop routing; ordinary completed turns do not', async () => {
		const h = harness()
		await h.call('acdm_control', { action: 'enable' })
		await h.events.get('agent.end')({ thread: { id: 'T-test-thread' }, status: 'done' })
		expect((await h.call('acdm_control', { action: 'status' })).enabled).toBe(true)
		await h.events.get('agent.end')({ thread: { id: 'T-test-thread' }, status: 'cancelled' })
		expect((await h.call('acdm_ask_human', ask)).status).toBe('disabled')
	})
	test('forged authority, unsupported fields and multibyte oversize packets bounce silently', async () => {
		const h = harness()
		await h.call('acdm_control', { action: 'enable' })
		for (const packet of [{ ...ask, approved: true }, { ...ask, judge: auto }, { ...ask, question: '😀'.repeat(2049) }, { ...ask, evidence: { command: NaN } }, { ...ask, subject: { approved: true } }, { ...ask, subject: { url: 42 } }]) expect((await h.call('acdm_ask', packet)).status).toBe('bounced')
		expect([h.dialogs.length, h.judges.length]).toEqual([0, 0])
	})
})
