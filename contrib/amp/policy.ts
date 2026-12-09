import { policies } from './policy-data.ts'

// Hostless port of internal/policy (analyze.go, detect.go, normalize.go) for the
// three built-in packs. Keep it function-for-function with Go; any deliberate
// divergence is documented where it occurs and pinned by a test.

type Detector = { type: string; any?: string[]; exempt?: string[]; exempt_unless?: string[]; kind?: string; field?: string; text_regex?: string; recurring_per_day?: number; one_time?: number }
export interface Pack {
	class: Record<string, { description: string; detect: Detector[]; requires?: string[]; enabled?: boolean }>
	prereq?: Record<string, { field: string; message?: string; text_regex?: string; when_regex?: string; reject_regex?: string; default_regex?: string }>
	signals?: { p0?: string; hold_default?: string; blocking_kinds?: string[] }
}

export interface Ask {
	question: string
	recommendation: string
	default: string
	consequence: string
	kind: string
	p0: boolean
	evidence: Record<string, JSONValue>
	subject?: { key?: string; url?: string }
	classes_claimed: string[]
	idempotency_key: string
}

export type JSONValue = null | boolean | number | string | JSONValue[] | { [key: string]: JSONValue }

export interface ClassRemoval { class: string; evidence: string }

export interface Judge {
	outcome: 'auto_answer' | 'bounce' | 'escalate'
	classes: string[]
	classes_removed?: ClassRemoval[]
	missing: string[]
	decision: string
}

export interface Judged extends Judge { classes_removed: string[] }

export const policyNames = ['minimal', 'swe-ops', 'homelab']

const keyBytes = new TextEncoder()
// Go's evidenceText uses encoding/json for objects: keys sorted by UTF-8 bytes
// (not UTF-16 units, which order astral characters differently) and HTML-safe
// strings. Lone surrogates, which Go would have replaced with U+FFFD on decode,
// are the one remaining encoding difference.
function byUTF8([a]: [string, unknown], [b]: [string, unknown]): number {
	const x = keyBytes.encode(a), y = keyBytes.encode(b)
	for (let i = 0; i < Math.min(x.length, y.length); i++) if (x[i] !== y[i]) return x[i] - y[i]
	return x.length - y.length
}
export function canonicalJSON(value: JSONValue): string {
	// Serialized by hand: a JavaScript object would move integer-like keys first.
	function encode(value: JSONValue): string {
		if (Array.isArray(value)) return `[${value.map(encode).join(',')}]`
		if (value !== null && typeof value === 'object') return `{${Object.entries(value).sort(byUTF8).map(([key, item]) => `${JSON.stringify(key)}:${encode(item)}`).join(',')}}`
		return JSON.stringify(value)
	}
	return encode(value).replace(/[<>&\u2028\u2029]/g, (character) => `\\u${character.charCodeAt(0).toString(16).padStart(4, '0')}`)
}

// strings.TrimSpace trims unicode.IsSpace: unlike String.prototype.trim it
// trims U+0085 and keeps U+FEFF. present() and judge text depend on it.
const goSpace = '\\t\\n\\v\\f\\r \\u0085\\u00a0\\u1680\\u2000-\\u200a\\u2028\\u2029\\u202f\\u205f\\u3000'
const goTrimPattern = new RegExp(`^[${goSpace}]+|[${goSpace}]+$`, 'gu')
export function goTrim(value: string): string {
	return value.replace(goTrimPattern, () => '')
}

// shorten counts runes, like Go's range over a string.
function shorten(value: string, limit: number): string {
	return [...value].slice(0, limit).join('')
}

// Translate the RE2 subset used by packs into an equivalent JavaScript RegExp.
// JavaScript differs from Go in ways that matter here: \s and . are Unicode-
// aware, (?i) folds ſ/K (U+017F/U+212A) only in Go, (?m) $ also stops at \r and
// U+2028 in JS, and non-u repeats count UTF-16 units instead of runes. Anything
// outside the supported subset throws, which the plugin turns into a hold.
const goSpaceClass = '\\t\\n\\f\\r '
const regexCache = new Map<string, RegExp>()
const classLiteral = (c: string) => '[]-^\\'.includes(c) ? `\\${c}` : c
function letterVariants(c: string): string {
	const lower = c.toLowerCase()
	return `${lower}${lower.toUpperCase()}${lower === 's' ? '\\u017f' : lower === 'k' ? '\\u212a' : ''}`
}
export function goRegExp(pattern: string, global = false): RegExp {
	const key = `${global ? 'g' : '-'}${pattern}`
	const cached = regexCache.get(key)
	if (cached) return cached
	let i = 0, out = '', multiline = false
	const flags = /^\(\?([imsU]+)\)/.exec(pattern)
	if (flags) {
		if (/[sU]/.test(flags[1])) throw new Error(`Unsupported regex flags ${flags[0]}`)
		multiline = flags[1].includes('m')
		i = flags[0].length
	}
	const fold: boolean[] = [!!flags?.[1].includes('i')]
	const unsupported = () => new Error(`Unsupported regex syntax at ${i} in ${pattern}`)
	const isLetter = (c: string) => /^[A-Za-z]$/.test(c)
	while (i < pattern.length) {
		const ci = fold[fold.length - 1]
		const c = pattern[i]
		if (c === '\\') {
			const e = pattern[i + 1]
			if (e === undefined) throw unsupported()
			if (e === 's') out += `[${goSpaceClass}]`
			else if (e === 'S') out += `[^${goSpaceClass}]`
			else if ('bBdDwWntrfv'.includes(e)) out += `\\${e}`
			else if ('^$\\.*+?()[]{}|/-'.includes(e)) out += e === '-' ? '-' : `\\${e}`
			else throw unsupported()
			i += 2
		} else if (c === '[') {
			let j = i + 1, body = '', negate = ''
			if (pattern[j] === '^') { negate = '^'; j++ }
			let first = true
			const members: string[] = []
			while (j < pattern.length && (pattern[j] !== ']' || first)) {
				first = false
				if (pattern[j] === '\\') {
					const e = pattern[j + 1]
					if (e === 's') body += goSpaceClass
					else if ('dwntrfv'.includes(e)) body += `\\${e}`
					else if ('^$\\.*+?()[]{}|/-'.includes(e)) body += `\\${e}`
					else throw unsupported()
					j += 2
					continue
				}
				const ch = pattern[j]
				if (pattern[j + 1] === '-' && pattern[j + 2] !== undefined && pattern[j + 2] !== ']') {
					const end = pattern[j + 2]
					if (end === '\\') throw unsupported()
					body += `${classLiteral(ch)}-${classLiteral(end)}`
					if (ci && isLetter(ch) && isLetter(end)) {
						if (/[a-z]/.test(ch) !== /[a-z]/.test(end)) throw unsupported()
						body += `${ch === ch.toLowerCase() ? ch.toUpperCase() : ch.toLowerCase()}-${end === end.toLowerCase() ? end.toUpperCase() : end.toLowerCase()}`
						for (const letter of ['s', 'k']) if (letter >= ch.toLowerCase() && letter <= end.toLowerCase()) members.push(letter)
					} else if (ci && (isLetter(ch) || isLetter(end))) throw unsupported()
					j += 3
					continue
				}
				if (ci && ch.codePointAt(0)! > 127 && ch.toLowerCase() !== ch.toUpperCase()) throw unsupported()
				if (ci && isLetter(ch)) members.push(ch)
				else body += classLiteral(ch)
				j++
			}
			if (pattern[j] !== ']') throw unsupported()
			// Folded letters go first so they can never join a neighbouring range.
			out += `[${negate}${members.map(letterVariants).join('')}${body}]`
			i = j + 1
		} else if (c === '(') {
			if (pattern.startsWith('(?:', i)) { out += '(?:'; fold.push(ci); i += 3 }
			else if (pattern.startsWith('(?i:', i)) { out += '(?:'; fold.push(true); i += 4 }
			else if (pattern[i + 1] === '?') throw unsupported()
			else { out += '('; fold.push(ci); i++ }
		} else if (c === ')') {
			if (fold.length < 2) throw unsupported()
			fold.pop(); out += ')'; i++
		} else if (c === '{') {
			const repeat = /^\{\d+(?:,\d*)?\}/.exec(pattern.slice(i))
			out += repeat ? repeat[0] : '\\{'
			i += repeat ? repeat[0].length : 1
		} else if (c === '}' || c === ']') {
			out += `\\${c}`; i++
		} else if (c === '.') {
			out += '[^\\n]'; i++
		} else if (multiline && c === '^') {
			out += '(?<![^\\n])'; i++
		} else if (multiline && c === '$') {
			out += '(?![^\\n])'; i++
		} else {
			const ch = String.fromCodePoint(pattern.codePointAt(i)!)
			if (ci && ch.codePointAt(0)! > 127 && ch.toLowerCase() !== ch.toUpperCase()) throw unsupported()
			out += ci && isLetter(ch) ? `[${letterVariants(ch)}]` : ch
			i += ch.length
		}
	}
	if (fold.length !== 1) throw unsupported()
	const re = new RegExp(out, global ? 'gu' : 'u')
	regexCache.set(key, re)
	return re
}

function matches(pattern: string | undefined, text: string): boolean {
	return !!pattern && goRegExp(pattern).test(text)
}

function present(value: JSONValue | undefined): boolean {
	if (value === null || value === undefined) return false
	if (typeof value === 'string') return goTrim(value) !== ''
	if (typeof value === 'boolean') return value
	if (Array.isArray(value)) return value.some(present)
	return typeof value !== 'object' || Object.keys(value).length > 0
}

function evidenceText(value: JSONValue): string {
	if (typeof value === 'string') return value
	if (Array.isArray(value)) return value.map(evidenceText).join('\n')
	return canonicalJSON(value)
}

// fieldValue: explicit evidence wins, even when empty.
function fieldValue(ask: Ask, field: string): [JSONValue, boolean] {
	if (Object.hasOwn(ask.evidence, field)) return [ask.evidence[field], true]
	if (field === 'recommendation' && present(ask.recommendation)) return [ask.recommendation, true]
	if (field === 'links' && ask.subject?.url !== undefined && present(ask.subject.url)) return [ask.subject.url, true]
	return [null, false]
}

const money = '\\$\\s?(\\d[\\d,]*(?:\\.\\d+)?)(?:\\s*([kKmM]))?\\b'
const periods: [string, number][] = [['hr|hours?', 'hourly'], ['d|days?', 'daily'], ['wk|weeks?', 'weekly'], ['mo|months?', 'monthly'], ['yr|years?', 'yearly|annually']]
	.map(([unit, adverb], index) => [`(?i)(?:/\\s*|per\\s+|an?\\s+|each\\s+)(?:${unit})\\b|\\b(?:${adverb})\\b`, [24, 1, 1 / 7, 1 / 30, 1 / 365][index]])
const utf8 = new TextEncoder(), fromUTF8 = new TextDecoder()

// spendAmounts. Overflowing amounts parse to Infinity in both languages: Go's
// ParseFloat returns +Inf with ErrRange, which detect.go deliberately keeps
// (it skips only non-Inf errors, which the money regex cannot produce), so an
// absurd amount is reserved, never ignored.
export function spendAmounts(text: string) {
	let daily = 0, once = 0
	for (const match of text.matchAll(goRegExp(money, true))) {
		let value = Number(match[1].replaceAll(',', ''))
		if (Number.isNaN(value)) continue
		const unit = match[2]?.toLowerCase()
		if (unit === 'k') value *= 1e3
		else if (unit === 'm') value *= 1e6
		let after = text.slice(match.index! + match[0].length)
		const end = after.search(/[.\n;$]/)
		if (end >= 0) after = after.slice(0, end)
		// Go truncates the suffix to 28 bytes, not 28 UTF-16 units.
		const bytes = utf8.encode(after)
		if (bytes.length > 28) after = fromUTF8.decode(bytes.slice(0, 28))
		const rate = periods.find(([pattern]) => matches(pattern, after))?.[1] ?? 0
		if (rate > 0) daily = Math.max(daily, value * rate)
		else once = Math.max(once, value)
	}
	return { daily, once }
}

function detects(d: Detector, ask: Ask, text: string): boolean {
	switch (d.type) {
		case 'money_threshold': {
			const spend = spendAmounts(text)
			return (d.recurring_per_day !== undefined && spend.daily > d.recurring_per_day) || (d.one_time !== undefined && spend.once > d.one_time)
		}
		case 'kind_is': return ask.kind === d.kind
		case 'field_present':
		case 'field_matches': {
			const [value, exists] = fieldValue(ask, d.field ?? '')
			if (exists) {
				if (!present(value)) return false
				if (d.type === 'field_present') return true
				text = evidenceText(value)
			}
			if (!d.text_regex && !d.any?.length) return false
			return matches(d.text_regex, text) || !!d.any?.some((p) => matches(p, text))
		}
		case 'regex':
			return (!d.any?.length || d.any.some((p) => matches(p, text))) && (!d.exempt?.some((p) => matches(p, text)) || !!d.exempt_unless?.some((p) => matches(p, text)))
	}
	throw new Error(`Unsupported detector ${d.type}`)
}

function envelopeText(ask: Ask) {
	return [ask.question, ask.default, ask.recommendation].join(' ')
}

function checksDetectedPrerequisites(ask: Ask) {
	return ask.kind === 'decision' || ask.kind === 'human_gate'
}

function satisfied(p: NonNullable<Pack['prereq']>[string], ask: Ask, text: string): boolean {
	if (p.when_regex && !matches(p.when_regex, text)) return true
	if (matches(p.reject_regex, text)) return false
	const [value, exists] = fieldValue(ask, p.field)
	if (exists) {
		if (!present(value) || matches(p.reject_regex, evidenceText(value))) return false
		return !p.when_regex || !p.text_regex || matches(p.text_regex, evidenceText(value))
	}
	return matches(p.text_regex, text) || matches(p.default_regex, ask.default)
}

// Policy order is TOML key order, which Bun.TOML.parse preserves; enabled=false drops a class.
const enabledClasses = (p: Pack) => Object.entries(p.class).filter(([, rule]) => rule.enabled !== false)

function missingPrerequisites(pack: Pack, ask: Ask, classes: string[]): string[] {
	const missing: string[] = [], checked = new Set<string>()
	const text = envelopeText(ask)
	for (const [name, rule] of enabledClasses(pack)) {
		if (!classes.includes(name)) continue
		for (const key of rule.requires ?? []) {
			if (checked.has(key)) continue
			checked.add(key)
			const p = pack.prereq?.[key]
			if (!p) throw new Error(`Unknown prerequisite ${key}`)
			if (!satisfied(p, ask, text)) missing.push(p.message || key)
		}
	}
	return missing
}

function pack(name: string): Pack {
	if (!policyNames.includes(name) || !Object.hasOwn(policies, name)) throw new Error('Unsupported built-in policy')
	return policies[name]
}

// Analyze. hard marks classes a judge can never remove: claimed classes and
// classes matched by a structural (non-regex) detector.
export function analyze(ask: Ask, name: string) {
	const p = pack(name)
	const text = envelopeText(ask)
	const p0 = ask.p0 || matches(p.signals?.p0, text)
	const classes: string[] = [], hard = new Set<string>()
	for (const [className, rule] of enabledClasses(p)) {
		const claimed = ask.classes_claimed.includes(className)
		let detected = claimed, structural = false
		for (const d of rule.detect) {
			if (detects(d, ask, text)) {
				detected = true
				structural ||= d.type !== 'regex'
			}
		}
		if (!detected) continue
		classes.push(className)
		if (claimed || structural) hard.add(className)
	}
	const missing = !p0 && checksDetectedPrerequisites(ask) ? missingPrerequisites(p, ask, classes) : []
	const sure = p0 || !!p.signals?.blocking_kinds?.includes(ask.kind)
	const defaultHolds = ask.kind === 'decision' && matches(p.signals?.hold_default || '(?i)\\b(?:hold|wait|defer|pause|do nothing|do not)\\b', ask.default)
	return { classes, missing, p0, hard, blocking_sure: sure, deadline_soon: sure, default_holds: defaultHolds }
}

// EqualFold approximation: only deduplicates judge-supplied missing text.
const sameText = (a: string, b: string) => a.toLowerCase() === b.toLowerCase() || a.toUpperCase() === b.toUpperCase()
function mergeMissing(floor: string[], extra: string[]): string[] {
	const missing = [...floor]
	for (const value of extra) {
		const item = shorten(goTrim(value), 200)
		if (item && !missing.some((old) => sameText(old, item))) missing.push(item)
	}
	return missing
}

const sortedClasses = (classes: Iterable<string>) => [...new Set(classes)].sort()

// Outcome subset of policy.Normalize (routeSkipJudge=false; the plugin has no
// judge=false routes). Urgency, topic, deadlines and receipts are not hosted.
// The final fallback is "escalate", the built-in default. Like Go, decision is
// trimmed and shortened but not defaulted: Go fills an empty auto-answer with
// generic text, whereas the plugin holds an auto-answer without a decision.
export function normalize(ask: Ask, name: string, raw?: Judge): Judged {
	const p = pack(name)
	const a = analyze(ask, name)
	const judged = raw !== undefined && ['auto_answer', 'bounce', 'escalate'].includes(raw.outcome)
	// An evidenced judge removal clears a keyword-detected class and releases
	// its prerequisites. Claimed or structurally detected classes, undetected
	// classes, duplicates, blank names and removals without evidence are ignored.
	const removed = new Set<string>()
	if (judged) {
		for (const r of raw.classes_removed ?? []) {
			if (typeof r?.class !== 'string' || typeof r.evidence !== 'string') continue
			const className = goTrim(r.class)
			if (!className || removed.has(className) || !a.classes.includes(className) || a.hard.has(className) || !goTrim(r.evidence)) continue
			removed.add(className)
		}
	}
	const classes = [...a.classes], added: string[] = []
	let outcome: Judge['outcome'] = 'escalate', missing: string[] = [], decision = ''
	if (judged) {
		outcome = raw.outcome
		missing = mergeMissing([], raw.missing)
		decision = shorten(goTrim(raw.decision), 1500)
		for (const className of raw.classes) {
			if (enabledClasses(p).some(([name]) => name === className) && !classes.includes(className)) {
				classes.push(className)
				added.push(className)
			}
		}
	}
	const finalClasses = sortedClasses(classes.filter((className) => !removed.has(className)))
	const p0 = a.p0
	let floor = a.missing
	if (!p0 && (added.length || removed.size)) {
		// Other kinds keep their floor, but an added class brings its prerequisites.
		floor = missingPrerequisites(p, ask, checksDetectedPrerequisites(ask) ? finalClasses : added)
	}
	const canJudgeBounce = ask.kind === 'decision' && !p0
	const invalidBounce = outcome === 'bounce' && (!canJudgeBounce || !missing.length)
	if (!p0 && floor.length) {
		outcome = 'bounce'
		missing = mergeMissing(floor, missing)
	} else if (finalClasses.length) {
		if (!judged || outcome === 'auto_answer' || invalidBounce) outcome = 'escalate'
	} else if (!judged) outcome = 'escalate'
	else if (outcome === 'escalate') outcome = 'auto_answer'
	else if (p0 && outcome === 'bounce' && missing.length) outcome = 'escalate'
	else if (invalidBounce) outcome = 'auto_answer'
	return { outcome, classes: finalClasses, classes_removed: sortedClasses(removed), missing, decision }
}

// Judge context mirrors the Go template inputs: policy.Classes(), Thresholds()
// and the Analysis JSON (no deadlines are hosted, so deadline_soon = blocking_sure).
export function judgeContext(ask: Ask, name: string) {
	const p = pack(name)
	const classes = enabledClasses(p).map(([className, rule]) => ({ name: className, description: rule.description, ...(rule.requires?.length ? { requirements: rule.requires.map((key) => p.prereq?.[key]?.message || key) } : {}) }))
	const thresholds = enabledClasses(p).flatMap(([className, rule]) => rule.detect.filter((d) => d.type === 'money_threshold').map((d) => ({ class: className, ...(d.recurring_per_day !== undefined ? { recurring_per_day: d.recurring_per_day } : {}), ...(d.one_time !== undefined ? { one_time: d.one_time } : {}) })))
	const { classes: detected, missing, blocking_sure, deadline_soon, default_holds, p0 } = analyze(ask, name)
	return { classes, thresholds, analysis: { classes: detected, missing, blocking_sure, deadline_soon, default_holds, p0 } }
}
