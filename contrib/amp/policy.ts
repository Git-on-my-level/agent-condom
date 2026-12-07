import { policies } from './policy-data.ts'

export interface Pack {
	class: Record<string, { description: string; detect: { type: string; any?: string[]; exempt?: string[]; exempt_unless?: string[]; kind?: string; recurring_per_day?: number; one_time?: number }[]; requires?: string[] }>
	prereq?: Record<string, { field: string; message: string; text_regex?: string; when_regex?: string; reject_regex?: string; default_regex?: string }>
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

// Go's evidenceText uses encoding/json for objects: stable keys and HTML-safe strings.
export function canonicalJSON(value: JSONValue): string {
	function sorted(value: JSONValue): JSONValue {
		if (Array.isArray(value)) return value.map(sorted)
		if (value !== null && typeof value === 'object') return Object.fromEntries(Object.entries(value).sort(([a], [b]) => a < b ? -1 : a > b ? 1 : 0).map(([key, item]) => [key, sorted(item)]))
		return value
	}
	return JSON.stringify(sorted(value)).replace(/[<>&\u2028\u2029]/g, (character) => `\\u${character.charCodeAt(0).toString(16).padStart(4, '0')}`)
}

function present(value: JSONValue): boolean {
	if (value === null) return false
	if (typeof value === 'string') return !!value.trim()
	if (typeof value === 'boolean') return value
	if (Array.isArray(value)) return value.some(present)
	return typeof value !== 'object' || Object.keys(value).length > 0
}

function evidenceText(value: JSONValue): string {
	if (typeof value === 'string') return value
	if (Array.isArray(value)) return value.map(evidenceText).join('\n')
	return canonicalJSON(value)
}

export interface Judge {
	outcome: 'auto_answer' | 'bounce' | 'escalate'
	classes: string[]
	missing: string[]
	decision: string
}

export const policyNames = ['minimal', 'swe-ops', 'homelab']

function matches(pattern: string | undefined, text: string) {
	if (!pattern) return false
	const flags = `${pattern.includes('(?i') ? 'i' : ''}${pattern.includes('(?m)') ? 'm' : ''}`
	return new RegExp(pattern.replace(/\(\?[im]\)/g, '').replace(/\(\?i:/g, '(?:'), flags).test(text)
}

function amounts(text: string) {
	let daily = 0, once = 0
	const periods: [string, string, number][] = [['hr|hours?', 'hourly', 24], ['d|days?', 'daily', 1], ['wk|weeks?', 'weekly', 1 / 7], ['mo|months?', 'monthly', 1 / 30], ['yr|years?', 'yearly|annually', 1 / 365]]
	for (const match of text.matchAll(/\$\s?(\d[\d,]*(?:\.\d+)?)(?:\s*([kKmM]))?\b/g)) {
		const value = Number(match[1].replaceAll(',', '')) * (match[2]?.toLowerCase() === 'k' ? 1e3 : match[2]?.toLowerCase() === 'm' ? 1e6 : 1)
		const suffix = text.slice(match.index + match[0].length).split(/[.\n;$]/, 1)[0].slice(0, 28)
		const rate = periods.find(([unit, adverb]) => matches(`(?i)(?:/\\s*|per\\s+|an?\\s+|each\\s+)(?:${unit})\\b|\\b(?:${adverb})\\b`, suffix))?.[2]
		if (rate) daily = Math.max(daily, value * rate)
		else once = Math.max(once, value)
	}
	return { daily, once }
}

// Built-in pack interpreter mirrors policy.Analyze: evidence does not feed text detectors.
export function analyze(ask: Ask, name: string) {
	const pack = policies[name]
	if (!pack) throw new Error('Unsupported built-in policy')
	const text = [ask.question, ask.default, ask.recommendation].join(' ')
	const p0 = ask.p0 || matches(pack.signals?.p0, text)
	const spend = amounts(text)
	const classes: string[] = [], missing: string[] = []
	const checked = new Set<string>()
	for (const [name, rule] of Object.entries(pack.class)) {
		const detected = rule.detect.some((d) => {
			if (d.type === 'kind_is') return ask.kind === d.kind
			if (d.type === 'money_threshold') return (d.recurring_per_day !== undefined && spend.daily > d.recurring_per_day) || (d.one_time !== undefined && spend.once > d.one_time)
			if (d.type !== 'regex') throw new Error(`Unsupported detector ${d.type}`)
			return (!d.any?.length || d.any.some((p) => matches(p, text))) && (!d.exempt?.some((p) => matches(p, text)) || !!d.exempt_unless?.some((p) => matches(p, text)))
		})
		if (!detected && !ask.classes_claimed.includes(name)) continue
		classes.push(name)
		if (ask.kind !== 'decision' || p0) continue
		for (const key of rule.requires ?? []) {
			if (checked.has(key)) continue
			checked.add(key)
			const p = pack.prereq?.[key]
			if (!p) throw new Error(`Unknown prerequisite ${key}`)
			if (p.when_regex && !matches(p.when_regex, text)) continue
			const value = Object.hasOwn(ask.evidence, p.field) ? ask.evidence[p.field] : p.field === 'recommendation' && present(ask.recommendation) ? ask.recommendation : p.field === 'links' && ask.subject?.url && present(ask.subject.url) ? ask.subject.url : undefined
			const satisfied = value !== undefined ? present(value) && !matches(p.reject_regex, evidenceText(value)) && (!p.when_regex || !p.text_regex || matches(p.text_regex, evidenceText(value))) : matches(p.text_regex, text) || matches(p.default_regex, ask.default)
			if (matches(p.reject_regex, text) || !satisfied) missing.push(p.message)
		}
	}
	return { classes, missing, p0 }
}

// Outcome subset of policy.Normalize; urgency, deadlines and channel routing are not hosted here.
export function normalize(ask: Ask, name: string, raw?: Judge, bypass = false): Judge {
	const a = analyze(ask, name)
	if (bypass) return { outcome: 'escalate', classes: [...a.classes].sort(), missing: [], decision: '' }
	const classes = [...new Set([...a.classes, ...(raw?.classes ?? []).filter((c) => Object.hasOwn(policies[name].class, c))])].sort()
	const missing = [...a.missing]
	for (const value of raw?.missing ?? []) {
		const item = [...value.trim()].slice(0, 200).join('')
		if (item && !missing.some((old) => old.toLowerCase() === item.toLowerCase())) missing.push(item)
	}
	let outcome = raw?.outcome ?? 'escalate'
	const canBounce = ask.kind === 'decision' && !a.p0
	const invalidBounce = outcome === 'bounce' && (!canBounce || !missing.length)
	if (canBounce && a.missing.length) outcome = 'bounce'
	else if (classes.length) {
		if (!raw || outcome === 'auto_answer' || invalidBounce) outcome = 'escalate'
	} else if (!raw) outcome = 'escalate'
	else if (outcome === 'escalate') outcome = 'auto_answer'
	else if (a.p0 && outcome === 'bounce' && missing.length) outcome = 'escalate'
	else if (invalidBounce) outcome = 'auto_answer'
	return { outcome, classes, missing, decision: raw?.decision ?? '' }
}
