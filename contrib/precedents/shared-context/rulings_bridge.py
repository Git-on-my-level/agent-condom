#!/usr/bin/env python3
"""shared-context rulings bridge for agent-condom (acdm).

Subcommands:
  read   acdm precedents_cmd: sync local cache via `ctx changes`, rank active
         rulings from v_binding_rulings against the ask, print Precedent[] JSON.
  write  acdm on_precedent_cmd: validate and commit an explicit standing
         precedent into rulings + ruling_events idempotently.
  audit  Verify immutability (_commits), supersession chains, partial
         supersession verbatim excerpts, and duplicate active topics.

Stdlib only (Python 3.9+); requires `ctx` on PATH (or --ctx-bin).
"""
import argparse
import hashlib
import json
import os
import re
import subprocess
import sys
import tempfile
import time
from pathlib import Path

STOPWORDS = frozenset(
    "a an and are as at be by for from has have how i if in into is it its may "
    "me my no not of on or our should that the their them then there these this "
    "to use we what when where which who will with would you your".split()
)
TOKEN_RE = re.compile(r"[a-z0-9][a-z0-9_-]{1,}")


def run_ctx(ctx_bin, workspace, args, timeout=15):
    cmd = [ctx_bin] + list(args)
    if workspace:
        cmd.extend(["--workspace", workspace])
    proc = subprocess.run(cmd, capture_output=True, text=True, timeout=timeout)
    if proc.returncode != 0:
        detail = (proc.stderr or proc.stdout or "").strip()
        raise RuntimeError(f"ctx {' '.join(args[:2])} failed ({proc.returncode}): {detail[:240]}")
    out = proc.stdout.strip()
    return json.loads(out) if out else {}


def query_all_binding(ctx_bin, workspace, circle, timeout=15):
    rows = []
    offset = 0
    page = 200
    sql = (
        "SELECT id, project, topic, decided_at, decider, kind, words, question, "
        "options_json, source_kind, source_ref, assurance, reading, status, "
        "condition_text, surviving_excerpts "
        "FROM v_binding_rulings ORDER BY decided_at DESC, id ASC LIMIT $1 OFFSET $2"
    )
    while True:
        res = run_ctx(
            ctx_bin, workspace,
            ["query", circle, sql, "--params", json.dumps([page, offset])],
            timeout=timeout,
        )
        batch = res.get("rows") or []
        rows.extend(batch)
        if len(batch) < page and not res.get("truncated"):
            break
        offset += len(batch)
        if not batch:
            break
    return rows


def load_cache(path):
    if not path or not path.exists():
        return None
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError):
        return None


def save_cache(path, data):
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(prefix=".rulings-cache-", dir=str(path.parent))
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            json.dump(data, fh, separators=(",", ":"))
        os.chmod(tmp, 0o600)
        os.replace(tmp, path)
    except Exception:
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise


def sync_bindings(ctx_bin, workspace, circle, cache_path, max_stale_s=86400, timeout=15):
    cached = load_cache(cache_path) if cache_path else None
    since_head = cached.get("head", -1) if isinstance(cached, dict) else -1
    now = time.time()
    try:
        probe_head = max(0, since_head)
        ch = run_ctx(
            ctx_bin, workspace,
            ["changes", circle, "--since-head", str(probe_head), "--limit", "1"],
            timeout=timeout,
        )
        current_head = int(ch.get("current_head", ch.get("head", 0)))
        if cached is not None and since_head == current_head:
            cached["checked_at"] = now
            if cache_path:
                save_cache(cache_path, cached)
            return cached.get("rows") or []
        rows = query_all_binding(ctx_bin, workspace, circle, timeout=timeout)
        payload = {"circle": circle, "head": current_head, "synced_at": now, "checked_at": now, "rows": rows}
        if cache_path:
            save_cache(cache_path, payload)
        return rows
    except Exception as exc:
        if cached is not None and (now - float(cached.get("synced_at") or 0)) <= max_stale_s:
            return cached.get("rows") or []
        raise RuntimeError(f"sync {circle} failed (no fresh cache): {exc}") from exc


def tokenize(text):
    return {t for t in TOKEN_RE.findall((text or "").lower()) if t not in STOPWORDS}


def ask_tokens(req):
    parts = [req.get("question") or ""]
    parts.extend(req.get("classes") or [])
    env = req.get("envelope") or {}
    if isinstance(env, dict):
        parts.append(env.get("recommendation") or "")
        parts.append(env.get("default") or "")
        subj = env.get("subject") or {}
        if isinstance(subj, dict):
            parts.append(subj.get("key") or "")
        ev = env.get("evidence") or {}
        if isinstance(ev, dict):
            for k in ("situation", "impact", "blast_radius", "command", "topic"):
                v = ev.get(k)
                if isinstance(v, str):
                    parts.append(v)
    return tokenize(" ".join(str(p) for p in parts if p))


def score_row(row, qtokens):
    if not qtokens:
        return 0.0
    hay_title = tokenize(f"{row.get('topic') or ''} {row.get('question') or ''}")
    hay_words = tokenize(f"{row.get('words') or ''} {row.get('reading') or ''}")
    title_hits = len(qtokens & hay_title)
    body_hits = len(qtokens & hay_words)
    return title_hits * 2.0 + body_hits


def to_precedent(row, target_project):
    words = (row.get("words") or "").strip()
    question = (row.get("question") or "").strip()
    topic = (row.get("topic") or "").strip()
    rid = row.get("id") or ""
    rule_text = words
    if topic:
        rule_text = f"[{topic}] {words}"
    elif question and question != words:
        rule_text = f"{question} -> {words}"
    opts = row.get("options_json")
    if isinstance(opts, str):
        try:
            opts = json.loads(opts)
        except json.JSONDecodeError:
            opts = []
    excerpts = row.get("surviving_excerpts")
    if isinstance(excerpts, str):
        try:
            excerpts = json.loads(excerpts)
        except json.JSONDecodeError:
            excerpts = []
    out = {
        "id": rid,
        "project": target_project,
        "classes": [],
        "rule_text": rule_text,
        "question": question,
        "words": words,
        "status": row.get("status") or "in_force",
        "created_by": row.get("decider") or "human",
        "created_at": row.get("decided_at") or "",
        "active": True,
    }
    if opts:
        out["options"] = opts
    if row.get("condition_text"):
        out["condition"] = row["condition_text"]
    if excerpts:
        out["surviving_excerpts"] = excerpts
    return out


def select_precedents(rows, req, limit=50):
    project = (req.get("project") or "default").strip()
    scoped = [r for r in rows if (r.get("project") in (project, "*"))]
    qtokens = ask_tokens(req)
    scored = [(score_row(r, qtokens), idx, r) for idx, r in enumerate(scoped)]
    if len(scoped) <= limit:
        scored.sort(key=lambda item: (-item[0], item[1]))
        chosen = [r for _, _, r in scored]
    else:
        matched = [item for item in scored if item[0] > 0]
        matched.sort(key=lambda item: (-item[0], item[1]))
        chosen = [r for _, _, r in matched[:limit]]
    return [to_precedent(r, project) for r in chosen]


def cmd_read(args):
    raw = sys.stdin.read().strip()
    req = json.loads(raw) if raw else {}
    cache_path = Path(args.cache).expanduser() if args.cache else None
    rows = sync_bindings(
        args.ctx_bin, args.workspace, args.circle, cache_path,
        max_stale_s=args.max_stale, timeout=args.timeout,
    )
    out = select_precedents(rows, req, limit=args.limit)
    json.dump(out, sys.stdout)
    sys.stdout.write("\n")


def deterministic_id(decided_at, words, question, source_ref):
    day = re.sub(r"[^0-9]", "", str(decided_at or ""))[:8] or time.strftime("%Y%m%d", time.gmtime())
    h = hashlib.sha256("\0".join([
        " ".join((words or "").split()),
        " ".join((question or "").split()),
        str(source_ref or ""),
    ]).encode("utf-8")).hexdigest()[:6]
    return f"r-{day}-{h}"


def cmd_write(args):
    raw = sys.stdin.read().strip()
    if not raw:
        raise RuntimeError("expected Precedent JSON on stdin")
    p = json.loads(raw)
    if p.get("status") == "context":
        return
    words = (p.get("words") or p.get("rule_text") or "").strip()
    question = (p.get("question") or p.get("rule_text") or "").strip()
    if not words or not question:
        raise RuntimeError("precedent requires non-empty words/rule_text")
    decided_at = p.get("created_at") or time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
    source_ref = p.get("source_escalation_id") or p.get("id") or "acdm:manual"
    rid = deterministic_id(decided_at, words, question, source_ref)
    status = p.get("status") if p.get("status") in ("in_force", "conditional") else "in_force"
    condition = (p.get("condition") or "").strip()
    if status == "conditional" and not condition:
        status = "in_force"
    options_json = json.dumps(p.get("options") or [])
    statements = [
        {
            "sql": (
                "INSERT INTO rulings (id, project, topic, decided_at, decider, kind, words, question, "
                "options_json, source_kind, source_ref, assurance, reading) "
                "VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9::jsonb,$10,$11,$12,$13) ON CONFLICT (id) DO NOTHING"
            ),
            "params": [
                rid,
                p.get("project") or "default",
                "",
                decided_at,
                p.get("created_by") or "human",
                "picked" if p.get("options") else "typed",
                words,
                question,
                options_json,
                "acdm",
                f"acdm:{source_ref}",
                2,
                (p.get("rule_text") or "") if (p.get("rule_text") or "").strip() != words else "",
            ],
        },
        {
            "sql": (
                "INSERT INTO ruling_events (event_id, ruling_id, status, condition_text, reason, at) "
                "VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (event_id) DO NOTHING"
            ),
            "params": [
                f"{rid}:init",
                rid,
                status,
                condition,
                "recorded from acdm",
                decided_at,
            ],
        },
    ]
    payload = {"circle": args.circle, "message": f"Record ruling {rid}", "statements": statements}
    res = run_ctx(
        args.ctx_bin, args.workspace,
        ["call", "commit", "--json-body", json.dumps(payload)],
        timeout=args.timeout,
    )
    json.dump({"ruling_id": rid, "commit": res}, sys.stdout)
    sys.stdout.write("\n")


def audit_data(rulings, events, partials, mutated_rulings):
    errors = []
    by_id = {r["id"]: r for r in rulings}
    for m in mutated_rulings:
        errors.append(f"immutability: ruling {m.get('pk') or m} had {m.get('op')} in _commits")

    latest = {}
    for ev in events:
        rid = ev["ruling_id"]
        if rid not in latest:
            latest[rid] = ev

    for rid, ev in latest.items():
        if ev.get("status") == "superseded":
            seen = {rid}
            cur = ev.get("superseded_by")
            while cur:
                if cur not in by_id:
                    errors.append(f"supersession: {rid} references missing target {cur}")
                    break
                if cur in seen:
                    errors.append(f"supersession: cycle detected involving {rid} -> {cur}")
                    break
                seen.add(cur)
                nxt = latest.get(cur)
                cur = nxt.get("superseded_by") if nxt and nxt.get("status") == "superseded" else None

    for ps in partials:
        src = by_id.get(ps["source_ruling_id"])
        if not src:
            errors.append(f"partial_supersession: missing source {ps['source_ruling_id']}")
        elif ps["surviving_excerpt"] not in (src.get("words") or ""):
            errors.append(
                f"partial_supersession {ps['id']}: excerpt not found verbatim in {ps['source_ruling_id']}"
            )

    active_topics = {}
    for rid, r in by_id.items():
        ev = latest.get(rid)
        if not ev or ev.get("status") not in ("in_force", "conditional"):
            continue
        topic = (r.get("topic") or "").strip()
        if topic:
            key = (r.get("project") or "", topic)
            active_topics.setdefault(key, []).append(rid)
    for (proj, topic), ids in sorted(active_topics.items()):
        if len(ids) > 1:
            errors.append(f"topic conflict ({proj}/{topic}): multiple active rulings {', '.join(ids)}")

    return {"ok": not errors, "rulings": len(rulings), "errors": errors}


def cmd_audit(args):
    q = lambda sql: (run_ctx(args.ctx_bin, args.workspace, ["query", args.circle, sql], timeout=args.timeout).get("rows") or [])
    rulings = q("SELECT id, project, topic, words FROM rulings ORDER BY id")
    events = q("SELECT event_id, ruling_id, status, superseded_by, at FROM ruling_events ORDER BY ruling_id, at DESC, event_id DESC")
    partials = q("SELECT id, source_ruling_id, replacement_ruling_id, surviving_excerpt FROM partial_supersessions ORDER BY id")
    # _commits records every audited row mutation in shared-context.
    mutated = []
    try:
        commits = q(
            "SELECT id, summary, diff FROM _commits WHERE summary IS NOT NULL ORDER BY seq DESC LIMIT 200"
        )
        for c in commits:
            diff = c.get("diff")
            if isinstance(diff, str):
                try:
                    diff = json.loads(diff)
                except json.JSONDecodeError:
                    diff = None
            if isinstance(diff, list):
                for entry in diff:
                    if entry.get("table") == "rulings" and entry.get("op") in ("UPDATE", "DELETE"):
                        mutated.append(entry)
    except Exception:
        pass
    report = audit_data(rulings, events, partials, mutated)
    json.dump(report, sys.stdout)
    sys.stdout.write("\n")
    if not report["ok"]:
        sys.exit(1)


def main():
    p = argparse.ArgumentParser(description="shared-context rulings bridge for acdm")
    p.add_argument("--workspace", default=os.environ.get("SHARED_CONTEXT_WORKSPACE", ""))
    p.add_argument("--circle", required=True, help="rulings circle slug (e.g. rulings or omi/rulings)")
    p.add_argument("--ctx-bin", default=os.environ.get("CTX_BIN", "ctx"))
    p.add_argument("--timeout", type=int, default=15)
    sub = p.add_subparsers(dest="cmd", required=True)

    r = sub.add_parser("read")
    r.add_argument("--cache", default=os.environ.get("ACDM_RULINGS_CACHE", ""))
    r.add_argument("--max-stale", type=int, default=86400)
    r.add_argument("--limit", type=int, default=50)
    r.set_defaults(func=cmd_read)

    w = sub.add_parser("write")
    w.set_defaults(func=cmd_write)

    a = sub.add_parser("audit")
    a.set_defaults(func=cmd_audit)

    args = p.parse_args()
    try:
        args.func(args)
    except Exception as exc:
        sys.stderr.write(f"rulings_bridge: {exc}\n")
        sys.exit(1)


if __name__ == "__main__":
    main()
