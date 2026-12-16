import { describe, expect, test } from 'bun:test'
import plugin from './acdm/index.ts'
import { corePin, evaluate } from './acdm/core.ts'

const ask = { question: 'Use blue in a fictional note?', recommendation: 'Use blue.', default: 'Hold; do nothing.', consequence: 'Reversible color choice; no real note or action.' }
const auto = { outcome: 'auto_answer', classes: [], missing: [], decision: 'Use blue for this reversible note.' }
const literal = "$& $$ $` $' {{json .Envelope}} {{json .Classes}} {{json .Thresholds}} {{json .Analysis}} {{json .Precedents}} {{.Now}}"

function harness({ confirm = async () => { throw new Error('unexpected human dialog') }, generate = async () => auto, implementation = plugin } = {}) {
	const tools = new Map(), commands = new Map(), events = new Map(), dialogs = [], notifications = [], messages = [], judges = []
	let dispose
	implementation({
		registerTool: (definition) => tools.set(definition.name, definition),
		registerCommand: (id, options, handler) => commands.set(id, { options, handler }),
		on: (name, handler) => events.set(name, handler),
		onDispose: (handler) => { dispose = handler },
		ai: { generate: async (request) => { judges.push(request); return generate(request) } },
	})
	const controller = new AbortController()
	const context = (id = 'T-test-thread') => ({ thread: { id, appendUserMessage: async (message) => messages.push(message) }, signal: controller.signal, ui: { confirm: async (dialog) => { dialogs.push(dialog); return confirm(dialog) }, notify: async (text) => notifications.push(text) } })
	const call = async (name, input, id) => JSON.parse(await tools.get(name).execute(input, context(id)))
	const command = (name, id) => commands.get(`acdm.${name}`).handler(context(id))
	return { call, command, context, commands, events, dialogs, notifications, messages, judges, controller, dispose: () => dispose() }
}

describe('automatic hostless routing', () => {
	test('fresh sessions route routine asks automatically and keep mandatory asks human-only', async () => {
		const h = harness({ confirm: async () => undefined })
		expect(await h.call('acdm_control', { action: 'status' })).toMatchObject({ enabled: true, policy: 'minimal', pending: 0 })
		expect(await h.call('acdm_ask', ask)).toMatchObject({ status: 'auto_answered', human_approval: false })
		expect(h.judges).toHaveLength(1)
		expect(h.dialogs).toHaveLength(0)
		expect(await h.call('acdm_ask_human', { ...ask, question: 'Human-only fictional decision?' })).toMatchObject({ status: 'held', human_approval: false })
		expect(h.dialogs).toHaveLength(1)
		expect(h.dialogs[0].requireHuman).toBe(true)
		expect(h.judges).toHaveLength(1)
		expect([h.notifications.length, h.messages.length]).toEqual([0, 0])
	})
	test('model control cannot enable routing or select policy, even when its schema is bypassed', async () => {
		const h = harness()
		await h.command('stop')
		for (const input of [{ action: 'enable' }, { action: 'enable', policy: 'swe-ops' }, { action: 'status', policy: 'homelab' }, { action: 'stop' }, { action: 'status', unknown: true }, { action: 'unknown' }, {}]) {
			await expect(h.call('acdm_control', input)).rejects.toThrow('Status only')
			expect(await h.call('acdm_control', { action: 'status' })).toMatchObject({ enabled: false, policy: 'minimal' })
		}
		expect((await h.call('acdm_ask_human', ask)).status).toBe('disabled')
		expect([h.dialogs.length, h.notifications.length, h.messages.length, h.judges.length]).toEqual([0, 1, 0, 0])
	})
	test('model control cannot stop or change a user-enabled session', async () => {
		const h = harness()
		await h.commands.get('acdm.enable').handler(h.context())
		for (const input of [{ action: 'stop' }, { action: 'enable', policy: 'homelab' }, { action: 'status', policy: 'swe-ops' }, { action: 'status', unknown: true }]) {
			await expect(h.call('acdm_control', input)).rejects.toThrow('Status only')
			expect(await h.call('acdm_control', { action: 'status' })).toMatchObject({ enabled: true, policy: 'minimal' })
		}
		expect([h.dialogs.length, h.notifications.length, h.messages.length, h.judges.length]).toEqual([0, 0, 1, 0])
	})
	test('judge envelope preserves replacement tokens and template-looking text literally', async () => {
		const h = harness()
		await h.commands.get('acdm.enable').handler(h.context())
		const packet = { ...ask, question: `Use blue in a fictional note? ${literal}`, recommendation: literal, default: literal, consequence: literal, evidence: { sample: [literal, { nested: literal }] }, subject: { key: literal, url: `https://example.com/${literal}` } }
		expect(await h.call('acdm_ask', packet)).toMatchObject({ status: 'auto_answered', human_approval: false, action_performed: false })
		const line = h.judges[0].prompt.split('\n').find((line) => line.startsWith('Request envelope: '))
		const { consequence, ...envelope } = packet
		const expected = { ...envelope, project: 'amp-hostless', kind: 'decision', idempotency_key: '' }
		expect(JSON.parse(line.slice('Request envelope: '.length))).toEqual(expected)
		expect(h.dialogs).toHaveLength(0)
	})
	test('judge receives actual upstream class metadata and numeric thresholds', async () => {
		const h = harness()
		await h.command('enable')
		expect((await h.call('acdm_ask', ask)).status).toBe('auto_answered')
		const prefix = 'Enabled classes and their requirements: '
		const line = h.judges[0].prompt.split('\n').find((line) => line.startsWith(prefix))
		expect(JSON.parse(line.slice(prefix.length))).toEqual(evaluate(ask, 'minimal').classes)
		expect(h.judges[0].prompt).toContain('"recurring_per_day":50')
		expect(h.judges[0].prompt).not.toContain('Use the money_threshold entries')
		expect(h.dialogs).toHaveLength(0)
	})
	test('read-only Go preview works while disabled and never supplies approval or configured authority', async () => {
		const h = harness()
		await h.command('stop')
		expect(await h.call('acdm_policy', { policy: 'minimal', ask: { ...ask, question: 'Rotate paſswords?' } })).toMatchObject({ mode: 'builtin_preview', core: corePin, human_approval: false, action_performed: false, judgment: { outcome: 'escalate', classes: ['credentials'] } })
		expect(await h.call('acdm_control', { action: 'status' })).toMatchObject({ enabled: false })
		for (const input of [{ policy: 'custom', ask }, { policy: 'minimal', ask, project: 'production' }, { policy: 'minimal', ask: { ...ask, project: 'production' } }]) await expect(h.call('acdm_policy', input)).rejects.toThrow()
		expect([h.dialogs.length, h.notifications.length, h.messages.length, h.judges.length]).toEqual([0, 1, 0, 0])
	})
	test('evidenced keyword removal reaches Go but cannot waive a claimed class or mandatory gate', async () => {
		const raw = { ...auto, classes_removed: [{ class: 'access', evidence: 'Only the fictional note mentions access; no permissions change.' }] }
		const h = harness({ generate: async () => raw, confirm: async () => undefined })
		await h.command('enable.swe-ops')
		const packet = { ...ask, question: 'Label a fictional note "grant access"?' }
		expect((await h.call('acdm_ask', packet)).status).toBe('auto_answered')
		expect(await h.call('acdm_ask', { ...packet, classes_claimed: ['access'] })).toMatchObject({ status: 'bounced', classes: ['access'] })
		expect((await h.call('acdm_ask', { ...packet, kind: 'human_gate' })).status).toBe('held')
		expect(h.dialogs).toHaveLength(1)
		expect(h.dialogs[0].requireHuman).toBe(true)
		expect(h.judges).toHaveLength(2)
	})
	test('load, ordinary turns and disabled calls are silent; controls are thread-scoped', async () => {
		const h = harness()
		expect([...h.commands.keys()]).toEqual(['acdm.enable', 'acdm.enable.swe-ops', 'acdm.enable.homelab', 'acdm.status', 'acdm.stop'])
		expect(h.events.has('tool.call')).toBe(false)
		expect(await h.events.get('agent.start')({ thread: { id: 'T-test-thread' } })).toMatchObject({ message: { display: false, content: expect.stringContaining('builtin:minimal') } })
		expect([h.dialogs.length, h.notifications.length, h.messages.length, h.judges.length]).toEqual([0, 0, 0, 0])
		await h.command('stop')
		expect(await h.events.get('agent.start')({ thread: { id: 'T-test-thread' } })).toBeUndefined()
		expect((await h.call('acdm_control', { action: 'status' })).enabled).toBe(false)
		expect((await h.call('acdm_ask_human', ask)).status).toBe('disabled')
		expect([h.dialogs.length, h.notifications.length, h.messages.length, h.judges.length]).toEqual([0, 1, 0, 0])
		await h.command('enable')
		expect((await h.call('acdm_control', { action: 'status' }, 'T-other-thread')).enabled).toBe(true)
		await h.command('stop')
		expect((await h.call('acdm_ask', ask)).status).toBe('disabled')
		expect([h.dialogs.length, h.notifications.length, h.messages.length, h.judges.length]).toEqual([0, 2, 1, 0])
	})
	test('enabled turns get quiet advisory guidance, never cross-thread activation or restored consent', async () => {
		const h = harness()
		await h.command('enable.swe-ops')
		expect(await h.events.get('agent.start')({ thread: { id: 'T-test-thread' } })).toMatchObject({ message: { display: false, content: expect.stringContaining('builtin:swe-ops') } })
		expect(await h.events.get('agent.start')({ thread: { id: 'T-other-thread' } })).toMatchObject({ message: { display: false, content: expect.stringContaining('builtin:minimal') } })
		await h.command('stop')
		expect(await h.events.get('agent.start')({ thread: { id: 'T-test-thread' } })).toBeUndefined()
		expect([h.dialogs.length, h.notifications.length, h.messages.length, h.judges.length]).toEqual([0, 1, 1, 0])
	})
	test('palette enable appends guidance once; status/stop notify only on explicit command', async () => {
		const h = harness()
		await h.commands.get('acdm.enable').handler(h.context())
		expect(h.messages).toHaveLength(1)
		expect(h.messages[0].content).toContain('Carry out explicit human instructions without asking for the same permission again')
		expect(h.messages[0].content).toContain('Routine Git inspection, task-only staging, commits and non-force pushes')
		expect(h.messages[0].content).toContain('Honor read-only and explicit no-commit/no-push instructions')
		expect(h.messages[0].content).toContain('scope materially changes')
		expect(h.messages[0].content).toContain('requires fresh human approval')
		await h.commands.get('acdm.status').handler(h.context())
		await h.commands.get('acdm.stop').handler(h.context())
		expect(h.notifications).toHaveLength(2)
		expect(h.dialogs).toHaveLength(0)
	})
	test('native commands select all policies and require stopping before a policy change', async () => {
		const h = harness()
		for (const [command, policy] of [['enable.swe-ops', 'swe-ops'], ['enable.homelab', 'homelab'], ['enable', 'minimal']]) {
			await h.command(command)
			expect(await h.call('acdm_control', { action: 'status' })).toMatchObject({ enabled: true, policy })
			await h.command(command)
			await expect(h.command(policy === 'minimal' ? 'enable.homelab' : 'enable')).rejects.toThrow('Stop before changing')
			expect(await h.call('acdm_control', { action: 'status' })).toMatchObject({ enabled: true, policy })
			await h.command('stop')
			expect(await h.call('acdm_control', { action: 'status' })).toMatchObject({ enabled: false, policy })
		}
		expect(h.messages).toHaveLength(3)
		expect(h.dialogs).toHaveLength(0)
		expect(h.judges).toHaveLength(0)
	})
	test('routine decisions are quiet advisory answers; repeats cannot cause another judgment or approval', async () => {
		const h = harness()
		await h.command('enable')
		const packet = { ...ask, idempotency_key: 'routine-1' }
		const first = await h.call('acdm_ask', packet)
		expect(first).toMatchObject({ status: 'auto_answered', decision: auto.decision, human_approval: false, action_performed: false })
		for (let i = 0; i < 20; i++) expect(await h.call('acdm_ask', packet)).toMatchObject({ status: 'auto_answered', decision: first.decision, duplicate: true, human_approval: false, action_performed: false })
		expect(await h.call('acdm_ask', { ...packet, question: 'Use green in a fictional note?' })).toMatchObject({ status: 'held', reason: expect.stringContaining('conflict'), human_approval: false })
		expect(h.judges).toHaveLength(1)
		expect([h.dialogs.length, h.notifications.length, h.messages.length]).toEqual([0, 0, 1])
	})
	test('routine question-only asks need no extra form and match the Go decision', async () => {
		for (const optional of [{}, { recommendation: '', default: '', consequence: '' }]) {
			const h = harness()
			const packet = { question: ask.question, ...optional }
			const expected = evaluate(packet, 'minimal', auto).judgment
			expect(expected).toMatchObject({ outcome: 'auto_answer', classes: [], missing: [] })
			expect(await h.call('acdm_ask', packet)).toMatchObject({ status: 'auto_answered', decision: expected.decision, human_approval: false, action_performed: false })
			expect(h.judges).toHaveLength(1)
			expect([h.dialogs.length, h.notifications.length, h.messages.length]).toEqual([0, 0, 0])
		}
	})
	test('a nonempty question remains required before judging', async () => {
		const h = harness()
		for (const packet of [{}, { question: '' }, { ...ask, question: ' \n\t' }]) expect((await h.call('acdm_ask', packet)).status).toBe('bounced')
		expect([h.judges.length, h.dialogs.length]).toEqual([0, 0])
	})
	test('only Go class prerequisites bounce incomplete reserved asks after judging', async () => {
		const h = harness()
		await h.command('enable.swe-ops')
		for (const packet of [{ question: 'Grant service-account access?' }, { ...ask, question: 'Grant service-account access?' }]) {
			const expected = evaluate(packet, 'swe-ops', auto).judgment
			expect(expected.outcome).toBe('bounce')
			expect(await h.call('acdm_ask', packet)).toMatchObject({ status: 'bounced', missing: expected.missing, classes: expected.classes, human_approval: false })
		}
		expect([h.judges.length, h.dialogs.length]).toEqual([2, 0])
	})
	test('classless escalation uses Go normalization without a human ping', async () => {
		const raw = { ...auto, outcome: 'escalate' }
		const expected = evaluate(ask, 'minimal', raw).judgment
		const h = harness({ generate: async () => raw })
		expect(expected).toMatchObject({ outcome: 'auto_answer', classes: [], missing: [] })
		expect(await h.call('acdm_ask', ask)).toMatchObject({ status: 'auto_answered', decision: expected.decision, human_approval: false })
		expect([h.judges.length, h.dialogs.length, h.notifications.length]).toEqual([1, 0, 0])
	})
	test('empty judge decisions use Go fallback text including a stated default', async () => {
		for (const fallback of ['', 'Keep the existing color.']) {
			const packet = { question: ask.question, default: fallback }
			const raw = { ...auto, decision: '' }
			const expected = evaluate(packet, 'minimal', raw).judgment
			const h = harness({ generate: async () => raw })
			expect(expected.outcome).toBe('auto_answer')
			expect(expected.decision.trim()).not.toBe('')
			if (fallback) expect(expected.decision).toContain(fallback)
			expect(await h.call('acdm_ask', packet)).toMatchObject({ status: 'auto_answered', decision: expected.decision, human_approval: false })
			expect([h.judges.length, h.dialogs.length]).toEqual([1, 0])
		}
	})
	test('unsupported claimed classes, judge classes and removals are ignored by Go', async () => {
		for (const [claimed, judged, removed] of [[['unknown'], [], []], [[], ['unknown'], []], [[], [], [{ class: 'unknown', evidence: 'Not an enabled policy class.' }]], [['unknown'], ['unknown'], [{ class: 'unknown', evidence: 'Not an enabled policy class.' }]]]) {
			for (const reserved of [false, true]) {
				const packet = { ...ask, classes_claimed: reserved ? [...claimed, 'access'] : claimed }
				const raw = { ...auto, classes: judged, classes_removed: removed }
				const expected = evaluate(packet, 'swe-ops', raw).judgment
				const h = harness({ generate: async () => raw })
				await h.command('enable.swe-ops')
				const result = await h.call('acdm_ask', packet)
				if (reserved) {
					expect(expected).toMatchObject({ outcome: 'bounce', classes: ['access'] })
					expect(result).toMatchObject({ status: 'bounced', missing: expected.missing, classes: expected.classes, human_approval: false })
				} else {
					expect(expected).toMatchObject({ outcome: 'auto_answer', classes: [], missing: [] })
					expect(result).toMatchObject({ status: 'auto_answered', decision: expected.decision, human_approval: false })
				}
				expect([h.judges.length, h.dialogs.length]).toEqual([1, 0])
			}
		}
	})
	test('judge failure and structurally invalid output hold quietly, never approve', async () => {
		for (const generate of [async () => { throw new Error('unavailable') }, ...[{}, { ...auto, outcome: 'unknown' }, { ...auto, classes: 'access' }, { ...auto, missing: [42] }, { ...auto, decision: null }, { ...auto, classes_removed: 'unknown' }, { ...auto, classes_removed: [{ class: 'unknown' }] }].map((raw) => async () => raw)]) {
			const h = harness({ generate })
			await h.command('enable')
			expect(await h.call('acdm_ask', ask)).toMatchObject({ status: 'held', human_approval: false })
			expect(h.dialogs).toHaveLength(0)
		}
	})
	test('native judge can add a reserved class but not bypass its completeness floor', async () => {
		const h = harness({ generate: async () => ({ ...auto, classes: ['access'] }) })
		await h.command('enable.swe-ops')
		expect(await h.call('acdm_ask', ask)).toMatchObject({ status: 'bounced', classes: ['access'] })
		expect(h.dialogs).toHaveLength(0)
	})
	test('structured evidence and subject links reach the real prerequisite floor quietly', async () => {
		const h = harness()
		await h.command('enable.swe-ops')
		const packet = { ...ask, question: 'Grant repository write access as described in the material?', subject: { key: 'fixture', url: 'https://example.com/review/42' }, evidence: { command: ['gh api repos/example/demo/rulesets'], deny_test: false } }
		const first = await h.call('acdm_ask', packet)
		expect(first).toMatchObject({ status: 'bounced', classes: ['access'], missing: ['a test showing what stays denied'], human_approval: false })
		expect(await h.call('acdm_ask', packet)).toMatchObject({ status: 'held', duplicate: true })
		expect(await h.call('acdm_ask', { ...packet, subject: { url: 'https://example.com/review/43' }, evidence: { ...packet.evidence, links: [] } })).toMatchObject({ status: 'bounced', missing: ['inline concrete facts and direct clickable links (do not point vaguely at linked material)', 'a test showing what stays denied'] })
		expect([h.dialogs.length, h.judges.length]).toEqual([0, 2])
	})
	test('structured evidence key order deduplicates but changed subject or evidence never reuses approval', async () => {
		const h = harness()
		await h.command('enable.swe-ops')
		const packet = { ...ask, question: 'Grant repository write access?', idempotency_key: 'structured', subject: { key: 'fixture', url: 'https://example.com/42' }, evidence: { command: { z: 'No real command.', a: 'Routing sample.' }, deny_test: false } }
		expect((await h.call('acdm_ask', packet)).status).toBe('bounced')
		expect(await h.call('acdm_ask', { ...packet, evidence: { deny_test: false, command: { a: 'Routing sample.', z: 'No real command.' } } })).toMatchObject({ status: 'held', duplicate: true })
		expect((await h.call('acdm_ask', { ...packet, subject: { ...packet.subject, url: 'https://example.com/43' } })).reason).toContain('conflict')
		expect((await h.call('acdm_ask', { ...packet, evidence: { ...packet.evidence, deny_test: null } })).reason).toContain('conflict')
		expect([h.dialogs.length, h.judges.length]).toEqual([0, 1])
	})
})

describe('noninterrupting human-gate and repetition tests', () => {
	test('one native card per exact pending action; changed idempotency content conflicts and no approval is reused', async () => {
		let resolve, options
		const h = harness({ confirm: (dialog) => { options = dialog; return new Promise((done) => { resolve = done }) } })
		await h.command('enable')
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
		await h.command('enable')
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
			await h.command('enable')
			expect((await h.call('acdm_ask', { ...ask, kind })).status).toBe('held')
			expect(h.dialogs).toHaveLength(1)
			expect(h.judges).toHaveLength(0)
		}
	})
	test('policy-reserved complete requests cannot be waived by a bare AI auto-answer', async () => {
		const h = harness({ confirm: async () => undefined })
		await h.command('enable')
		expect((await h.call('acdm_ask', { ...ask, question: 'Delete a fictional database?' })).status).toBe('held')
		expect(h.dialogs[0].message).toContain('destructive')
		expect(h.judges).toHaveLength(1)
	})
	test('decline, no attribution, UI failure, stop, cancellation and disposal cannot approve', async () => {
		for (const behavior of ['decline', 'false', 'unattributed', 'failure', 'stop', 'cancel', 'dispose']) {
			let h
			h = harness({ confirm: async (dialog) => {
				if (behavior === 'failure') throw new Error('no UI')
				if (behavior !== 'unattributed') dialog.onAnswered({ responder: { userID: 'user-test-human' } })
				if (behavior === 'stop') await h.command('stop')
				if (behavior === 'cancel') h.controller.abort()
				if (behavior === 'dispose') h.dispose()
				return behavior === 'decline' ? undefined : behavior === 'false' ? false : {}
			} })
			await h.command('enable')
			expect(await h.call('acdm_ask_human', ask)).toMatchObject({ status: 'held', human_approval: false })
		}
	})
	test('cancelled requests hold without disabling routing for later turns', async () => {
		const h = harness()
		h.controller.abort()
		expect(await h.call('acdm_ask_human', ask)).toMatchObject({ status: 'held', human_approval: false })
		expect((await h.call('acdm_control', { action: 'status' })).enabled).toBe(true)
		expect([h.dialogs.length, h.judges.length]).toEqual([0, 0])
		const restarted = harness()
		expect(await restarted.call('acdm_ask', ask)).toMatchObject({ status: 'auto_answered', human_approval: false })
	})
	test('forged authority, unsupported fields and multibyte oversize packets bounce silently', async () => {
		const h = harness()
		await h.command('enable')
		for (const packet of [{ ...ask, approved: true }, { ...ask, judge: auto }, { ...ask, question: '😀'.repeat(2049) }, { ...ask, evidence: { command: NaN } }, { ...ask, subject: { approved: true } }, { ...ask, subject: { url: 42 } }]) expect((await h.call('acdm_ask', packet)).status).toBe('bounced')
		expect([h.dialogs.length, h.judges.length]).toEqual([0, 0])
	})
})
