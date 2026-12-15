// Amp transport types and deduplication. Policy evaluation lives in upstream Go.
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

export interface Judge {
	outcome: 'auto_answer' | 'bounce' | 'escalate'
	classes: string[]
	classes_removed?: { class: string; evidence: string }[]
	missing: string[]
	decision: string
}

export const policyNames = ['minimal', 'swe-ops', 'homelab']

export function canonicalJSON(value: JSONValue): string {
	function sorted(value: JSONValue): JSONValue {
		if (Array.isArray(value)) return value.map(sorted)
		if (value !== null && typeof value === 'object') return Object.fromEntries(Object.entries(value).sort(([a], [b]) => a < b ? -1 : a > b ? 1 : 0).map(([key, item]) => [key, sorted(item)]))
		return value
	}
	return JSON.stringify(sorted(value))
}
