import { afterAll, beforeAll, describe, expect, test } from 'bun:test'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
// The shipped single-file bundle; build.ts --check proves it matches the sources.
import plugin from './acdm.ts'
import { goRegExp, normalize } from './policy.ts'
import { policies } from './policy-data.ts'

const root = resolve(dirname(fileURLToPath(import.meta.url)), '../..')
// Disposable fixtures only: a fresh directory under the OS temp dir, removed afterwards.
const scratch = mkdtempSync(join(tmpdir(), 'acdm-amp-parity-'))
afterAll(() => rmSync(scratch, { recursive: true, force: true }))
const binary = join(scratch, 'acdm')
const routine = {
	question: 'Use blue in a fictional note?', recommendation: 'Use blue.',
	default: 'Hold; do nothing.', consequence: 'The fictional note stays unchanged.',
	kind: 'decision', p0: false, evidence: {}, classes_claimed: [], idempotency_key: 'parity',
}
const auto = { outcome: 'auto_answer', classes: [], missing: [], decision: 'Use blue.' }
const accessEvidence = { command: 'gh api repos/example/demo/rulesets', deny_test: 'An unrelated account stays denied.' }
const deleteDb = { question: 'Delete a fictional database?' }
const remove = (evidence, name = 'destructive') => ({ ...auto, classes_removed: [{ class: name, evidence }] })
const accessMissing = ['a test showing what stays denied', 'the exact command that makes the access change']

// Each case runs the real Go `acdm eval` and the shipped plugin's own call
// sequence (acdm_control enable, then acdm_ask/acdm_ask_human with the judge
// stubbed to `raw`). Go's reference is --judge-raw when the plugin consults the
// judge, and --no-judge when it does not (human-only asks, or a judge failure,
// which falls back to the same deterministic floor). `expected` is Go's
// literal outcome; `amp` is set only for a deliberate fail-closed divergence.
// `direct` compares normalize() alone for guard paths the plugin never reaches.
const cases = [
	{ label: 'minimal / judge failure on a routine ask holds (Go escalates via final fallback)', policy: 'minimal', expected: 'escalate', amp: 'held' },
	{ label: 'minimal / valid routine judge auto-answers', policy: 'minimal', raw: auto, expected: 'auto_answer' },
	{ label: 'minimal / reserved destructive cannot auto-answer', policy: 'minimal', ask: deleteDb, raw: auto, expected: 'escalate', classes: ['destructive'] },
	{ label: 'homelab / privileged system operation is reserved', policy: 'homelab', ask: { question: 'Run sudo systemctl restart nginx?' }, raw: auto, expected: 'escalate', classes: ['sudo_system'] },
	{ label: 'homelab / one-time exact $100 remains routine', policy: 'homelab', ask: { question: 'Allocate $100 once?' }, raw: auto, expected: 'auto_answer', classes: [] },
	{ label: 'homelab / one-time $100.01 is reserved', policy: 'homelab', ask: { question: 'Allocate $100.01 once?' }, raw: auto, expected: 'escalate', classes: ['purchase'] },
	{ label: 'swe-ops / one-time exact $500 remains routine', ask: { question: 'Allocate $500 once?' }, raw: auto, expected: 'auto_answer', classes: [] },
	{ label: 'swe-ops / one-time $500.01 needs prerequisites', ask: { question: 'Allocate $500.01 once?' }, raw: auto, expected: 'bounce', classes: ['spend'] },
	{ label: 'swe-ops / daily exact $50 remains routine', ask: { question: 'Allocate $50/day?' }, raw: auto, expected: 'auto_answer', classes: [] },
	{ label: 'swe-ops / daily $50.01 needs prerequisites', ask: { question: 'Allocate $50.01/day?' }, raw: auto, expected: 'bounce', classes: ['spend'] },
	{ label: 'swe-ops / monthly exact $1500 is $50 per day', ask: { question: 'Allocate $1500/month?' }, raw: auto, expected: 'auto_answer', classes: [] },
	{ label: 'swe-ops / monthly $1500.01 exceeds daily threshold', ask: { question: 'Allocate $1500.01/month?' }, raw: auto, expected: 'bounce', classes: ['spend'] },
	{ label: 'swe-ops / hourly $2 is below daily threshold', ask: { question: 'Allocate $2/hour?' }, raw: auto, expected: 'auto_answer', classes: [] },
	{ label: 'swe-ops / hourly $2.09 exceeds daily threshold', ask: { question: 'Allocate $2.09/hour?' }, raw: auto, expected: 'bounce', classes: ['spend'] },
	{ label: 'swe-ops / overflowing amount is reserved, never skipped', ask: { question: `Allocate $1${'0'.repeat(400)} once?` }, raw: auto, expected: 'bounce', classes: ['spend'] },
	{ label: 'swe-ops / internal Grafana UI exemption', ask: { question: 'Change internal Grafana UI colors?' }, raw: auto, expected: 'auto_answer', classes: [] },
	{ label: 'swe-ops / customer web app overrides Grafana exemption', ask: { question: 'Change Grafana UI in the customer-facing web app?' }, raw: auto, expected: 'bounce', classes: ['user_visible'] },
	{ label: 'swe-ops / incomplete access bounces when the judge fails', ask: { question: 'Grant repository write access?' }, expected: 'bounce', classes: ['access'] },
	{ label: 'swe-ops / complete access escalates despite auto-answer', ask: { question: 'Grant repository write access?', evidence: accessEvidence }, raw: auto, expected: 'escalate', classes: ['access'] },
	{ label: 'swe-ops / empty structured command overrides inline command', ask: { question: 'Grant repository write access using gh api repos/example/demo/rulesets; unrelated users stay denied?', evidence: { ...accessEvidence, command: '' } }, raw: auto, expected: 'bounce' },
	{ label: 'swe-ops / circular recommendation cannot be approved', ask: { question: 'Grant repository write access?', recommendation: 'Review and decide.', evidence: accessEvidence }, raw: auto, expected: 'bounce' },
	{ label: 'swe-ops / opaque linked material requires direct links', ask: { question: 'Grant repository write access as described in the material?', evidence: accessEvidence }, raw: auto, expected: 'bounce' },
	{ label: 'swe-ops / direct structured link satisfies opaque material prerequisite', ask: { question: 'Grant repository write access as described in the material?', evidence: { ...accessEvidence, links: 'https://example.com/review/42' } }, raw: auto, expected: 'escalate' },
	{ label: 'swe-ops / opaque structured link is not a direct URL', ask: { question: 'Grant repository write access as described in the material?', evidence: { ...accessEvidence, links: 'See the linked issue.' } }, raw: auto, expected: 'bounce' },
	{ label: 'swe-ops / array evidence satisfies access prerequisites', ask: { question: 'Grant repository write access?', evidence: { command: ['gh api repos/example/demo/rulesets'], deny_test: [null, false, 'Unrelated users stay denied.'] } }, raw: auto, expected: 'escalate' },
	{ label: 'swe-ops / false evidence overrides inline deny test', ask: { question: 'Grant repository write access? Unrelated users stay denied.', evidence: { ...accessEvidence, deny_test: false } }, raw: auto, expected: 'bounce' },
	{ label: 'swe-ops / empty array evidence overrides inline command', ask: { question: 'Grant repository write access using gh api repos/example/demo/rulesets?', evidence: { ...accessEvidence, command: [] } }, raw: auto, expected: 'bounce' },
	{ label: 'swe-ops / empty object evidence is absent', ask: { question: 'Grant repository write access?', evidence: { ...accessEvidence, deny_test: {} } }, raw: auto, expected: 'bounce' },
	{ label: 'swe-ops / numeric zero evidence is present', ask: { question: 'Allocate $501 once?', evidence: { cost: 0, blast_radius: { rollback: 'Cancel fictional allocation.' } } }, raw: auto, expected: 'escalate' },
	{ label: 'swe-ops / object evidence retains rejection text', ask: { question: 'Grant repository write access?', evidence: { ...accessEvidence, recommendation: { text: 'Review and decide.' } } }, raw: auto, expected: 'bounce' },
	{ label: 'swe-ops / subject URL satisfies direct references', ask: { question: 'Grant repository write access as described in the material?', subject: { key: 'fixture-42', url: 'https://example.com/review/42' }, evidence: accessEvidence }, raw: auto, expected: 'escalate' },
	{ label: 'swe-ops / empty links evidence overrides subject URL', ask: { question: 'Grant repository write access as described in the material?', subject: { url: 'https://example.com/review/42' }, evidence: { ...accessEvidence, links: [] } }, raw: auto, expected: 'bounce' },
	{ label: 'swe-ops / nested array direct links flatten like Go', ask: { question: 'Grant repository write access as described in the material?', evidence: { ...accessEvidence, links: [null, ['https://example.com/review/42']] } }, raw: auto, expected: 'escalate' },
	{ label: 'swe-ops / explicit P0 skips access prerequisites', ask: { question: 'Grant repository write access?', p0: true }, raw: auto, expected: 'escalate' },
	{ label: 'swe-ops / textual SEV0 skips access prerequisites', ask: { question: 'SEV0: grant repository write access?' }, raw: auto, expected: 'escalate' },
	{ label: 'swe-ops / unsupported claimed class holds (Go ignores it)', ask: { classes_claimed: ['fictional_class'] }, raw: auto, expected: 'auto_answer', amp: 'held' },
	{ label: 'swe-ops / unsupported judge class holds (Go ignores it)', raw: { ...auto, classes: ['fictional_class'] }, expected: 'auto_answer', amp: 'held' },
	{ label: 'swe-ops / supported claimed class enforces prerequisites', ask: { classes_claimed: ['access'] }, raw: auto, expected: 'bounce', classes: ['access'] },
	{ label: 'swe-ops / valid routine bounce retains missing facts', raw: { ...auto, outcome: 'bounce', missing: ['Which shade?'] }, expected: 'bounce' },
	{ label: 'swe-ops / bounce without missing facts becomes auto-answer', raw: { ...auto, outcome: 'bounce' }, expected: 'auto_answer' },
	{ label: 'swe-ops / classless escalation holds (Go auto-answers)', raw: { ...auto, outcome: 'escalate' }, expected: 'auto_answer', amp: 'held' },
	{ label: 'swe-ops / P0 bounce with missing facts escalates', ask: { p0: true }, raw: { ...auto, outcome: 'bounce', missing: ['Which shade?'] }, expected: 'escalate' },
	{ label: 'swe-ops / ui_approval keeps its class without kind prerequisites', ask: { kind: 'ui_approval' }, raw: auto, expected: 'escalate', classes: ['user_visible'] },
	{ label: 'swe-ops / routine human_gate opens a card without the judge', ask: { kind: 'human_gate' }, raw: auto, expected: 'escalate', classes: [] },

	// #14: evidenced judge removals.
	{ label: 'minimal / evidenced removal clears a keyword class', policy: 'minimal', ask: deleteDb, raw: remove('The database is explicitly fictional.'), expected: 'auto_answer', classes: [] },
	{ label: 'minimal / blank-evidence removal is ignored', policy: 'minimal', ask: deleteDb, raw: remove(' \t'), expected: 'escalate', classes: ['destructive'] },
	{ label: 'minimal / NEL-only evidence is blank, like Go TrimSpace', policy: 'minimal', ask: deleteDb, raw: remove('\u0085'), expected: 'escalate', classes: ['destructive'] },
	{ label: 'minimal / claimed class cannot be removed', policy: 'minimal', ask: { ...deleteDb, classes_claimed: ['destructive'] }, raw: remove('Fictional.'), expected: 'escalate', classes: ['destructive'] },
	{ label: 'minimal / money-threshold class cannot be removed', policy: 'minimal', ask: { question: 'Allocate $600 once?' }, raw: remove('Fictional.', 'spend'), expected: 'escalate', classes: ['spend'] },
	{ label: 'minimal / undetected class removal changes nothing', policy: 'minimal', ask: deleteDb, raw: remove('Fictional.', 'credentials'), expected: 'escalate', classes: ['destructive'] },
	{ label: 'minimal / padded and duplicate removals apply once', policy: 'minimal', ask: deleteDb, raw: { ...auto, classes_removed: [{ class: ' destructive ', evidence: 'Fictional.' }, { class: 'destructive', evidence: 'Again.' }, { class: '', evidence: 'Blank.' }] }, expected: 'auto_answer', classes: [] },
	{ label: 'minimal / string classes_removed is ignored', policy: 'minimal', ask: deleteDb, raw: { ...auto, classes_removed: 'destructive' }, expected: 'escalate', classes: ['destructive'] },
	{ label: 'minimal / bare-name removal entries are ignored', policy: 'minimal', ask: deleteDb, raw: { ...auto, classes_removed: ['destructive', null] }, expected: 'escalate', classes: ['destructive'] },
	{ label: 'minimal / removal without evidence field is ignored', policy: 'minimal', ask: deleteDb, raw: { ...auto, classes_removed: [{ class: 'destructive' }, { class: 'destructive', evidence: 5 }] }, expected: 'escalate', classes: ['destructive'] },
	{ label: 'swe-ops / removal releases the removed class prerequisites', ask: { question: 'Grant repository write access?' }, raw: remove('Read-only fixture; nothing is granted.', 'access'), expected: 'auto_answer', classes: [] },
	{ label: 'swe-ops / removal keeps other classes and their prerequisites', ask: { question: 'Grant repository write access to delete the fixture table?' }, raw: remove('Fixture only.', 'deletion'), expected: 'bounce', classes: ['access'] },
	{ label: 'swe-ops / removal on a human gate is unavailable without the judge', ask: { kind: 'human_gate', question: 'Grant repository write access?', evidence: accessEvidence }, raw: remove('Fixture.', 'access'), expected: 'escalate', classes: ['access'] },

	// #15: human_gate prerequisites.
	{ label: 'swe-ops / incomplete reserved human_gate bounces', ask: { kind: 'human_gate', question: 'Grant repository write access?' }, raw: auto, expected: 'bounce', classes: ['access'], missing: accessMissing },
	{ label: 'swe-ops / complete reserved human_gate escalates', ask: { kind: 'human_gate', question: 'Grant repository write access?', evidence: accessEvidence }, expected: 'escalate', classes: ['access'] },
	{ label: 'swe-ops / P0 reserved human_gate skips prerequisites', ask: { kind: 'human_gate', question: 'Grant repository write access?', p0: true }, expected: 'escalate', classes: ['access'] },
	{ label: 'swe-ops / claimed spend on human_gate needs cost', ask: { kind: 'human_gate', question: 'Restore the fixture copy?', classes_claimed: ['spend'] }, expected: 'bounce', classes: ['spend'] },
	{ label: 'swe-ops / acdm_ask_human applies the decision floor', tool: 'acdm_ask_human', ask: { question: 'Grant repository write access?' }, raw: auto, expected: 'bounce', classes: ['access'], missing: accessMissing },
	{ label: 'swe-ops / judged human_gate with incomplete reserved class bounces', direct: true, ask: { kind: 'human_gate', question: 'Grant repository write access?' }, raw: auto, expected: 'bounce' },
	{ label: 'swe-ops / judge-added class on ui_approval brings prerequisites', direct: true, ask: { kind: 'ui_approval' }, raw: { ...auto, classes: ['access'] }, expected: 'bounce' },
	{ label: 'swe-ops / nondecision judge bounce without floor gaps is invalid', direct: true, ask: { kind: 'human_gate' }, raw: { ...auto, outcome: 'bounce', missing: ['Which shade?'] }, expected: 'auto_answer' },

	// #15: judge-added classes and merged missing.
	{ label: 'swe-ops / judge-added class with unmet prerequisites bounces', raw: { ...auto, classes: ['access'] }, expected: 'bounce', classes: ['access'], missing: accessMissing },
	{ label: 'swe-ops / judge-added class merges judge missing items', raw: { ...auto, outcome: 'escalate', classes: ['spend'], missing: ['the vendor quote', ' The vendor quote '] }, expected: 'bounce', classes: ['spend'], missing: ['the blast radius and how to roll it back', 'the cost: USD per day for recurring spend, or the one-time amount', 'the vendor quote'] },
	{ label: 'swe-ops / judge-added class with met prerequisites escalates', ask: { evidence: accessEvidence }, raw: { ...auto, outcome: 'escalate', classes: ['access'] }, expected: 'escalate', classes: ['access'] },
	{ label: 'swe-ops / P0 judge-added class escalates', ask: { p0: true }, raw: { ...auto, classes: ['access'] }, expected: 'escalate', classes: ['access'] },
	{ label: 'minimal / judge-added class without prerequisites escalates', policy: 'minimal', raw: { ...auto, outcome: 'escalate', classes: ['spend'] }, expected: 'escalate', classes: ['spend'] },

	// RE2 vs JavaScript regex dialect (fail-open before the translator).
	{ label: 'swe-ops / Kelvin sign folds like Go (?i)', ask: { question: 'Rotate the private \u212Aeys?' }, raw: auto, expected: 'bounce', classes: ['access'] },
	{ label: 'minimal / repeat bounds count runes, not UTF-16 units', policy: 'minimal', ask: { question: `Delete ${'\u{1F600}'.repeat(40)} database?` }, raw: auto, expected: 'escalate', classes: ['destructive'] },
	{ label: 'swe-ops / \\s is ASCII-only in period suffixes', ask: { question: 'Allocate $600 per\u00A0year?' }, raw: auto, expected: 'bounce', classes: ['spend'] },
	{ label: 'swe-ops / period suffix window is 28 bytes', ask: { question: `Allocate $1000 ${'\u2014'.repeat(8)} a year?` }, raw: auto, expected: 'bounce', classes: ['spend'] },
	{ label: 'swe-ops / NEL-only evidence is absent', ask: { question: 'Grant repository write access?', evidence: { ...accessEvidence, deny_test: '\u0085' } }, raw: auto, expected: 'bounce', classes: ['access'] },
]

beforeAll(() => {
	const build = Bun.spawnSync(['go', 'build', '-o', binary, './cmd/acdm'], { cwd: root, env: process.env })
	expect(build.exitCode, build.stderr.toString()).toBe(0)
	for (const policy of ['minimal', 'swe-ops', 'homelab']) {
		const home = join(scratch, policy)
		mkdirSync(home)
		writeFileSync(join(home, 'config.toml'), `version = 1
[judge]
chain = []
final = "escalate"
[project.parity]
extends = "builtin:${policy}"
`)
	}
}, 120_000)

function sorted(values) {
	return [...(values ?? [])].sort()
}

function goEval(index, policy, ask, raw) {
	// consequence belongs to the Amp confirmation packet, not Go's Envelope.
	const { consequence, ...envelope } = ask
	const args = [binary, 'eval', '--file', '-']
	if (raw) {
		const rawPath = join(scratch, `raw-${index}.json`)
		writeFileSync(rawPath, JSON.stringify(raw))
		args.push('--judge-raw', rawPath)
	} else args.push('--no-judge')
	const evaluated = Bun.spawnSync(args, {
		cwd: scratch, env: { ...process.env, ACDM_HOME: join(scratch, policy) },
		stdin: Buffer.from(JSON.stringify({ ...envelope, project: 'parity' })),
	})
	expect(evaluated.exitCode, evaluated.stderr.toString()).toBe(0)
	return JSON.parse(evaluated.stdout.toString())
}

// Drive the shipped plugin exactly as Amp would, with no real UI or AI.
async function viaPlugin(policy, tool, ask, raw) {
	const tools = new Map(), dialogs = [], judges = []
	plugin({
		registerTool: (definition) => tools.set(definition.name, definition),
		registerCommand: () => {}, on: () => {}, onDispose: () => {},
		ai: { generate: async (request) => { judges.push(request); if (!raw) throw new Error('judge unavailable'); return structuredClone(raw) } },
	})
	const ctx = { thread: { id: 'T-parity', appendUserMessage: async () => {} }, signal: new AbortController().signal, ui: { confirm: async (dialog) => { dialogs.push(dialog); return undefined }, notify: async () => {} } }
	await tools.get('acdm_control').execute({ action: 'enable', policy }, ctx)
	const result = JSON.parse(await tools.get(tool).execute(ask, ctx))
	expect(result.human_approval).toBe(false)
	const outcome = result.status === 'bounced' ? 'bounce' : result.status === 'auto_answered' ? 'auto_answer' : dialogs.length ? 'escalate' : result.status
	return { outcome, classes: sorted(result.classes), missing: sorted(result.missing), judged: judges.length > 0 }
}

describe('real Go acdm eval ↔ shipped Amp plugin routing parity (no AI, daemon, or dialogs)', () => {
	for (const [index, entry] of cases.entries()) {
		test(entry.label, async () => {
			const policy = entry.policy ?? 'swe-ops'
			const ask = { ...routine, ...entry.ask, idempotency_key: `parity-${index}` }
			if (entry.direct) {
				const go = goEval(index, policy, ask, entry.raw)
				const ts = normalize(ask, policy, entry.raw)
				expect(go.outcome).toBe(entry.expected)
				expect({ outcome: ts.outcome, classes: ts.classes, missing: sorted(ts.missing) }).toEqual({ outcome: go.outcome, classes: sorted(go.classes), missing: sorted(go.missing) })
				return
			}
			const tool = entry.tool ?? 'acdm_ask'
			const amp = await viaPlugin(policy, tool, ask, entry.raw)
			// Go's reference uses the judge only when the plugin actually consulted it
			// (deliberate divergences compare with Go as normally judged).
			const go = goEval(index, policy, ask, amp.judged || entry.amp ? entry.raw : undefined)
			// Literal controls prevent two implementations agreeing on the wrong boundary.
			expect(go.outcome).toBe(entry.expected)
			if (entry.classes) expect(sorted(go.classes)).toEqual(entry.classes)
			if (entry.missing) expect(sorted(go.missing)).toEqual(sorted(entry.missing))
			if (entry.amp) {
				expect(amp.outcome).toBe(entry.amp)
				return
			}
			expect(amp.outcome).toBe(go.outcome)
			expect(amp.classes).toEqual(sorted(go.classes))
			// Go keeps judge missing items on escalations too; the plugin reports them only on bounce.
			if (go.outcome === 'bounce') expect(amp.missing).toEqual(sorted(go.missing))
		})
	}
})

describe('RE2 ↔ translated JavaScript regex differential', () => {
	test('every built-in pack pattern matches exactly like Go regexp on adversarial text', () => {
		const dir = join(scratch, 're2')
		mkdirSync(dir)
		writeFileSync(join(dir, 'go.mod'), 'module re2probe\n\ngo 1.24\n')
		writeFileSync(join(dir, 'main.go'), `package main

import (
	"encoding/json"
	"os"
	"regexp"
)

func main() {
	var in struct{ Patterns, Inputs []string }
	if err := json.NewDecoder(os.Stdin).Decode(&in); err != nil {
		panic(err)
	}
	out := make([][]bool, len(in.Patterns))
	for i, p := range in.Patterns {
		re := regexp.MustCompile(p)
		for _, s := range in.Inputs {
			out[i] = append(out[i], re.MatchString(s))
		}
	}
	_ = json.NewEncoder(os.Stdout).Encode(out)
}
`)
		const patterns = new Set(['\\$\\s?(\\d[\\d,]*(?:\\.\\d+)?)(?:\\s*([kKmM]))?\\b'])
		for (const pack of Object.values(policies)) {
			for (const rule of Object.values(pack.class)) for (const d of rule.detect) for (const p of [...(d.any ?? []), ...(d.exempt ?? []), ...(d.exempt_unless ?? [])]) patterns.add(p)
			for (const p of Object.values(pack.prereq ?? {})) for (const key of ['text_regex', 'when_regex', 'reject_regex', 'default_regex']) if (p[key]) patterns.add(p[key])
			for (const key of ['p0', 'hold_default']) if (pack.signals?.[key]) patterns.add(pack.signals[key])
		}
		const words = ['sudo', 'delete', 'the database', 'grant', 'access', 'IAM', 'ruleset', 'user-visible', 'UI', 'grafana', 'prometheus', 'customer-facing', 'web app', 'recommend', 'review and decide', 'proceed', 'described in the material', 'https://x.io/a', '$', '500', '1,000.5', 'k', 'per', 'day', 'a year', 'gcloud', 'run', '`cmd --x`', 'screenshot', 'stays denied', 'P0', 'SEV 1', "don't", 'hold', 'backups', 'send', 'customers', 'private keys', 'secret', 'service-account', '.github/workflows/', 'firewall', 'reformat']
		const separators = [' ', ' ', '\u00A0', '\u2028', '\r', '\n', '\t', '\v', '\u0085', '\u017F', '\u212A', '\u{1F600}', '\u00E9', '.', '-', ';', '', '\u0130', '\u00DF']
		let seed = 7
		const next = (n) => { seed = (seed * 1103515245 + 12345) & 0x7fffffff; return seed % n }
		const inputs = []
		for (let i = 0; i < 3000; i++) {
			let text = ''
			for (let j = 1 + next(8); j > 0; j--) {
				let word = words[next(words.length)]
				const variant = next(10)
				if (variant === 0) word = word.toUpperCase()
				else if (variant === 1) word = word.replaceAll('s', '\u017F')
				else if (variant === 2) word = word.replace(/k/gi, '\u212A')
				text += word + separators[next(separators.length)]
				if (next(6) === 0) text += '\u{1F600}'.repeat(next(40))
			}
			inputs.push(text)
		}
		const list = [...patterns]
		const probe = Bun.spawnSync(['go', 'run', '.'], { cwd: dir, env: { ...process.env, GOWORK: 'off', GOFLAGS: '-mod=mod' }, stdin: Buffer.from(JSON.stringify({ Patterns: list, Inputs: inputs })) })
		expect(probe.exitCode, probe.stderr.toString()).toBe(0)
		const want = JSON.parse(probe.stdout.toString())
		const diffs = []
		list.forEach((pattern, i) => inputs.forEach((input, j) => { if (goRegExp(pattern).test(input) !== want[i][j]) diffs.push({ pattern, input, go: want[i][j] }) }))
		expect(diffs.slice(0, 5)).toEqual([])
	}, 120_000)
})
