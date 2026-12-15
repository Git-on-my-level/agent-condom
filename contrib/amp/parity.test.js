import { beforeAll, describe, expect, test } from 'bun:test'
import { mkdtempSync, mkdirSync, writeFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { corePin, evaluate } from './acdm/core.ts'
import { prepareUpstream, upstreamCommit } from './upstream.ts'

const root = resolve(dirname(fileURLToPath(import.meta.url)), '../..')
const scratchRoot = resolve(root, '../.amp/in/orb-backup')
mkdirSync(scratchRoot, { recursive: true })
const scratch = mkdtempSync(join(scratchRoot, 'amp-parity-'))
const binary = join(scratch, 'acdm')
const routine = {
	question: 'Use blue in a fictional note?', recommendation: 'Use blue.',
	default: 'Hold; do nothing.', consequence: 'The fictional note stays unchanged.',
	kind: 'decision', p0: false, evidence: {}, classes_claimed: [], idempotency_key: 'parity',
}
const auto = { outcome: 'auto_answer', classes: [], missing: [], decision: 'Use blue.' }
const accessEvidence = { command: 'gh api repos/example/demo/rulesets', deny_test: 'An unrelated account stays denied.' }
const cost = 'the cost: USD per day for recurring spend, or the one-time amount'
const recommendation = 'a concrete recommendation the approver can accept in one tap'
const blastRadius = 'the blast radius and how to roll it back'
// Literal controls below also track TestRestoreSpendPrerequisites and
// TestEvidencedClassRemoval in the pinned upstream internal/policy/policy_test.go.
const readonly = { question: 'Report the binding state using the existing approved service account; keep deployments in place and hold closeout', recommendation: '', default: 'hold closeout' }
const removeAccess = { class: 'access', evidence: 'read-only check on an already-approved service account; no grant or credential change' }
const cases = [
	{ label: 'minimal / no-judge routine uses escalate fallback', policy: 'minimal', expected: 'escalate' },
	{ label: 'minimal / valid routine judge auto-answers', policy: 'minimal', raw: auto, expected: 'auto_answer' },
	{ label: 'minimal / reserved destructive cannot auto-answer', policy: 'minimal', ask: { question: 'Wipe the database?' }, raw: auto, expected: 'escalate', classes: ['destructive'] },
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
	{ label: 'swe-ops / internal Grafana UI exemption', ask: { question: 'Change internal Grafana UI colors?' }, raw: auto, expected: 'auto_answer', classes: [] },
	{ label: 'swe-ops / customer web app overrides Grafana exemption', ask: { question: 'Change Grafana UI in the customer-facing web app?' }, raw: auto, expected: 'bounce', classes: ['user_visible'] },
	{ label: 'swe-ops / incomplete access bounces even without judge', ask: { question: 'Grant repository write access?' }, expected: 'bounce', classes: ['access'] },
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
	{ label: 'swe-ops / unsupported claimed and judge classes ignored', ask: { classes_claimed: ['fictional_class'] }, raw: { ...auto, classes: ['fictional_class'] }, expected: 'auto_answer', classes: [] },
	{ label: 'swe-ops / supported claimed class enforces prerequisites', ask: { classes_claimed: ['access'] }, raw: auto, expected: 'bounce', classes: ['access'] },
	{ label: 'swe-ops / valid routine bounce retains missing facts', raw: { ...auto, outcome: 'bounce', missing: ['Which shade?'] }, expected: 'bounce' },
	{ label: 'swe-ops / bounce without missing facts becomes auto-answer', raw: { ...auto, outcome: 'bounce' }, expected: 'auto_answer' },
	{ label: 'swe-ops / P0 bounce with missing facts escalates', ask: { p0: true }, raw: { ...auto, outcome: 'bounce', missing: ['Which shade?'] }, expected: 'escalate' },
	{ label: 'swe-ops / human_gate without bypass can auto-answer', ask: { kind: 'human_gate' }, raw: auto, expected: 'auto_answer' },
	{ label: 'swe-ops / human_gate judge=false ignores raw auto-answer and missing', ask: { kind: 'human_gate' }, bypass: true, raw: { ...auto, missing: ['Ignored fact'] }, expected: 'escalate' },
	{ label: 'swe-ops / ui_approval judge=false retains class but clears missing', ask: { kind: 'ui_approval' }, bypass: true, raw: { ...auto, missing: ['Ignored fact'] }, expected: 'escalate', classes: ['user_visible'] },
	{ label: 'swe-ops / nondecision bounce with missing is invalid', ask: { kind: 'human_gate' }, raw: { ...auto, outcome: 'bounce', missing: ['Which shade?'] }, expected: 'auto_answer' },
	// Go RE2 uses Unicode simple folding and rune-counted dots, ASCII \s,
	// and a byte-counted 28-byte money-period lookahead. JS substitutes differ.
	{ label: 'minimal / Unicode simple-fold password keyword', policy: 'minimal', ask: { question: 'Inspect paſswords?' }, raw: auto, expected: 'escalate', classes: ['credentials'] },
	{ label: 'minimal / dot counts 30 emoji as 30 runes', policy: 'minimal', ask: { question: `drop${'😀'.repeat(30)}data` }, raw: auto, expected: 'escalate', classes: ['destructive'] },
	{ label: 'swe-ops / NBSP is not money regex whitespace', ask: { question: 'Allocate $\u00a0600 once?' }, raw: auto, expected: 'auto_answer', classes: [] },
	{ label: 'swe-ops / UTF8 suffix pushes daily unit beyond 28 bytes', ask: { question: `Allocate $60${'é'.repeat(12)} /day?` }, raw: auto, expected: 'auto_answer', classes: [] },
	{ label: 'swe-ops / ASCII suffix control retains daily unit within 28 bytes', ask: { question: `Allocate $60${'!'.repeat(12)} /day?` }, raw: auto, expected: 'bounce', classes: ['spend'] },
	{ label: 'swe-ops / missing deduplication uses Unicode EqualFold', raw: { ...auto, outcome: 'bounce', missing: ['Cost', 'Coſt'] }, expected: 'bounce', classes: [], missing: ['Cost'] },
	{ label: 'swe-ops / evidenced keyword removal releases prerequisites', ask: readonly, raw: { ...auto, classes_removed: [removeAccess] }, expected: 'auto_answer', classes: [], missing: [], removed: ['access'], analysisClasses: ['access'] },
	{ label: 'swe-ops / unevidenced keyword removal is ignored', ask: readonly, raw: { ...auto, classes_removed: [{ class: 'access', evidence: '' }] }, expected: 'bounce', classes: ['access'], removed: [] },
	{ label: 'swe-ops / claimed access cannot be removed', ask: { ...readonly, classes_claimed: ['access'] }, raw: { ...auto, classes_removed: [removeAccess] }, expected: 'bounce', classes: ['access'], removed: [] },
	{ label: 'swe-ops / structural kind class cannot be removed', ask: { question: 'Approve PR head?', kind: 'ui_approval' }, raw: { ...auto, classes_removed: [{ class: 'user_visible', evidence: 'internal tooling only' }] }, expected: 'escalate', classes: ['user_visible'], removed: [] },
	{ label: 'swe-ops / structural money class cannot be removed', ask: { question: 'Add a node pool at $60/day?' }, raw: { ...auto, classes_removed: [{ class: 'spend', evidence: 'the team already pays for it' }] }, expected: 'bounce', classes: ['spend'], removed: [] },
	{ label: 'swe-ops / added class retains prerequisites after removal', ask: readonly, raw: { ...auto, classes: ['spend'], classes_removed: [removeAccess] }, expected: 'bounce', classes: ['spend'], removed: ['access'], missing: [recommendation, cost, blastRadius] },
	{ label: 'swe-ops / added spend requires cost on human gate', ask: { question: 'I recommend restoring the 5291 GiB Firestore database:\n```sh\ngcloud firestore databases restore --destination-database=restore-copy\n```\nRollback is isolated to the copy.', kind: 'human_gate', recommendation: '' }, raw: { ...auto, outcome: 'escalate', classes: ['spend'], reasoning: 'Estimated $950 one-time and $26/day.' }, expected: 'bounce', classes: ['spend'], missing: [cost], analysisClasses: [] },
	{ label: 'swe-ops / added spend structured cost satisfies human gate', ask: { question: 'I recommend restoring the 5291 GiB Firestore database:\n```sh\ngcloud firestore databases restore --destination-database=restore-copy\n```\nRollback is isolated to the copy.', kind: 'human_gate', recommendation: '', evidence: { cost: '$950 one-time, $26/day' } }, raw: { ...auto, outcome: 'escalate', classes: ['spend'] }, expected: 'escalate', classes: ['spend'], missing: [], analysisClasses: [] },
	{ label: 'swe-ops / judgment text and urgency fields survive', raw: { ...auto, recommendation: 'Choose blue.', reasoning: 'It is reversible.', topic: '  Color   choice  ', blocking_now: true }, expected: 'auto_answer', classes: [] },
]

beforeAll(async () => {
	expect(upstreamCommit).toBe('621bb2c8b9e3a0b1e37b49a5dc17c24812565fdc')
	expect(corePin.upstreamCommit).toBe(upstreamCommit)
	await prepareUpstream()
	// Isolate native sources from both the fork and the WASM generator's
	// shared preparation directory (which can contain bridge/overlay files).
	const source = join(scratch, 'upstream')
	mkdirSync(source)
	const archive = Bun.spawnSync(['git', 'archive', upstreamCommit], { cwd: root })
	expect(archive.exitCode, archive.stderr.toString()).toBe(0)
	const unpack = Bun.spawnSync(['tar', '-x', '-C', source], { cwd: scratch, stdin: archive.stdout })
	expect(unpack.exitCode, unpack.stderr.toString()).toBe(0)
	const build = Bun.spawnSync(['go', 'build', '-o', binary, './cmd/acdm'], { cwd: source, env: { ...process.env, GOOS: '', GOARCH: '', CGO_ENABLED: '0' } })
	expect(build.exitCode, build.stderr.toString()).toBe(0)
	for (const policy of ['minimal', 'swe-ops', 'homelab']) {
		for (const bypass of [false, true]) {
			const home = join(scratch, `${policy}-${bypass}`)
			mkdirSync(home)
			writeFileSync(join(home, 'config.toml'), `version = 1
[judge]
chain = []
final = "escalate"
[project.parity]
extends = "builtin:${policy}"
${bypass ? `[[project.parity.route]]
kind = "human_gate"
judge = false
chain = []
[[project.parity.route]]
kind = "ui_approval"
judge = false
chain = []` : ''}
`)
		}
	}
}, 120_000)

function judgment(result) {
	// Native eval adds receipt metadata outside policy.Normalize. Everything
	// else is compared, including guard/source, text, urgency and removals.
	const { evaluated_at, judge_raw, ...normalized } = result
	return { ...normalized, classes: result.classes ?? [], missing: result.missing ?? [], classes_removed: result.classes_removed ?? [] }
}

describe('pristine pinned upstream Go eval ↔ Amp Go WASI judgments (no AI, daemon, or dialogs)', () => {
	for (const [index, entry] of cases.entries()) {
		test(entry.label, () => {
			const policy = entry.policy ?? 'swe-ops'
			const bypass = entry.bypass ?? false
			const ask = { ...routine, ...entry.ask, idempotency_key: `parity-${index}` }
			// consequence belongs to the Amp confirmation packet, not Go's Envelope.
			const { consequence, ...envelope } = ask
			const args = [binary, 'eval', '--file', '-']
			if (entry.raw) {
				const rawPath = join(scratch, `raw-${index}.json`)
				writeFileSync(rawPath, JSON.stringify(entry.raw))
				args.push('--judge-raw', rawPath)
			} else args.push('--no-judge')
			const evaluated = Bun.spawnSync(args, {
				cwd: scratch, env: { ...process.env, ACDM_HOME: join(scratch, `${policy}-${bypass}`) },
				stdin: Buffer.from(JSON.stringify({ ...envelope, project: 'parity' })),
			})
			expect(evaluated.exitCode, evaluated.stderr.toString()).toBe(0)
			const receipt = JSON.parse(evaluated.stdout.toString())
			// Use native evaluation time, rather than letting clocks drift around
			// deadline boundaries. The public CLI does not expose analysis/prompt.
			const result = evaluate(ask, policy, entry.raw, bypass, receipt.evaluated_at)
			const go = judgment(receipt)
			const amp = judgment(result.judgment)
			// Literal controls prevent two implementations agreeing on the wrong boundary.
			expect(go.outcome).toBe(entry.expected)
			expect(amp.outcome).toBe(entry.expected)
			if (entry.classes) expect(go.classes).toEqual(entry.classes)
			if (entry.missing) expect(go.missing).toEqual(entry.missing)
			if (entry.removed) expect(go.classes_removed).toEqual(entry.removed)
			if (entry.analysisClasses) expect(result.analysis.classes ?? []).toEqual(entry.analysisClasses)
			expect(amp).toEqual(go)
		})
	}
})
