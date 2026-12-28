#!/usr/bin/env python3
"""gbasin/rulings bridge for agent-condom (acdm).

Subcommands:
  read   acdm precedents_cmd: queries a local gbasin/rulings Git ledger via
         `rulings search` + `rulings show` and emits Precedent[] JSON.
         Exits non-zero on search failure so acdm fails loud.
  write  acdm on_precedent_cmd: records an explicit standing precedent into the
         Git ledger via `rulings record -`.

Stdlib only (Python 3.9+); requires `rulings` on PATH (or --rulings-bin).
"""
import argparse
import json
import os
import re
import subprocess
import sys
import time


def run_rulings(bin_path, repo, args, stdin_text=None, timeout=20):
    cmd = [bin_path, "--repo", repo] + list(args)
    proc = subprocess.run(cmd, input=stdin_text, capture_output=True, text=True, timeout=timeout)
    if proc.returncode != 0:
        detail = (proc.stderr or proc.stdout or "").strip()
        raise RuntimeError(f"rulings {' '.join(args[:2])} failed ({proc.returncode}): {detail[:240]}")
    return proc.stdout


def extract_section(body, heading):
    m = re.search(rf"(?:^|\n)## {re.escape(heading)}[^\n]*\n([\s\S]*?)(?=\n## |\Z)", body)
    return m.group(1) if m else ""


def extract_quotes(section_text):
    lines = [line[2:] if line.startswith("> ") else line[1:] for line in section_text.splitlines() if line.startswith(">")]
    return "\n".join(lines).strip()


VALID_ID_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$")


def normalize_rfc3339(value):
    s = str(value or "").strip()
    if not s:
        return None
    if re.fullmatch(r"\d{4}-\d{2}-\d{2}", s):
        return s + "T00:00:00Z"
    s = s.replace(" ", "T", 1)
    if re.fullmatch(r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})", s):
        return s
    if re.fullmatch(r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?", s):
        return s + "Z"
    return None


def parse_ruling_markdown(rid, raw_md, project):
    status = "in_force"
    m = re.match(r"^---\n([\s\S]*?)\n---\n([\s\S]*)$", raw_md)
    header, body = (m.group(1), m.group(2)) if m else ("", raw_md)
    sm = re.search(r"^status:\s*(.+)$", header, re.M)
    if sm:
        raw_status = sm.group(1).strip()
        if raw_status == "conditional":
            status = "conditional"
        elif raw_status != "in force":
            return None
    words = extract_quotes(extract_section(body, "Words")) or extract_quotes(extract_section(body, "His words"))
    question = extract_quotes(extract_section(body, "The question")) or extract_quotes(extract_section(body, "Question"))
    if not words:
        return None
    dm = re.search(r"^- date:\s*(\S+)", body, re.M)
    decider_m = re.search(r"^- decider:\s*(.+)$", body, re.M)
    cond_m = re.search(r'^- condition:\s*"(.+)"$', body, re.M)
    out = {
        "id": rid,
        "project": project,
        "classes": [],
        "rule_text": f"{question} -> {words}" if question else words,
        "question": question,
        "words": words,
        "status": status,
        "created_by": decider_m.group(1).strip() if decider_m else "human",
        "active": True,
    }
    if dm:
        created_at = normalize_rfc3339(dm.group(1))
        if created_at:
            out["created_at"] = created_at
    if cond_m:
        out["condition"] = cond_m.group(1)
    return out


def parse_search_ids(output):
    output = output.strip()
    if not output:
        return []
    try:
        parsed = json.loads(output)
        hits = parsed if isinstance(parsed, list) else (
            parsed.get("results") or parsed.get("hits") or parsed.get("rulings") or []
            if isinstance(parsed, dict) else []
        )
        ids = []
        for x in hits:
            val = (x.get("id") or x.get("name")) if isinstance(x, dict) else (x if isinstance(x, str) else None)
            if val and VALID_ID_RE.match(str(val)) and str(val) not in ids:
                ids.append(str(val))
        return ids
    except json.JSONDecodeError:
        pass
    ids = []
    for match in re.finditer(r"\b(r-\d{8}-[0-9a-f]{6})\b", output):
        if match.group(1) not in ids:
            ids.append(match.group(1))
    return ids


def cmd_read(args):
    raw = sys.stdin.read().strip()
    req = json.loads(raw) if raw else {}
    project = (req.get("project") or "default").strip()
    query = (req.get("question") or "").strip()
    if not query:
        env = req.get("envelope") or {}
        query = (env.get("question") or "").strip() if isinstance(env, dict) else ""
    if not query:
        json.dump([], sys.stdout)
        sys.stdout.write("\n")
        return
    search_args = ["search", "--json"]
    if args.approach:
        search_args.extend(["--approach", args.approach])
    search_args.extend(["--", query])
    out = run_rulings(args.rulings_bin, args.repo, search_args, timeout=args.timeout)
    ids = parse_search_ids(out)[: args.limit]
    precedents = []
    for rid in ids:
        if not VALID_ID_RE.match(rid):
            continue
        md = run_rulings(args.rulings_bin, args.repo, ["show", "--", rid], timeout=args.timeout)
        item = parse_ruling_markdown(rid, md, project)
        if item:
            precedents.append(item)
    json.dump(precedents, sys.stdout)
    sys.stdout.write("\n")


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
    date = str(p.get("created_at") or "")[:10] or time.strftime("%Y-%m-%d", time.gmtime())
    raw_opts = p.get("options") or []
    was_picked = any(isinstance(o, dict) and o.get("picked") for o in raw_opts)
    rec = {
        "date": date,
        "decider": p.get("created_by") or "human",
        "kind": "picked" if was_picked else "typed",
        "words": words,
        "question": question,
        "session": f"acdm:{p.get('project') or 'default'}",
        "message": p.get("source_escalation_id") or p.get("id") or date,
    }
    if p.get("options"):
        rec["options"] = p["options"]
    if p.get("rule_text") and p["rule_text"].strip() != words:
        rec["reading"] = p["rule_text"].strip()
    rec_args = ["record", "-"]
    if args.no_push:
        rec_args.append("--no-push")
    out = run_rulings(args.rulings_bin, args.repo, rec_args, stdin_text=json.dumps(rec), timeout=args.timeout)
    sys.stdout.write(out)


def main():
    p = argparse.ArgumentParser(description="gbasin/rulings bridge for acdm")
    p.add_argument("--repo", default=os.environ.get("RULINGS_REPO", ""), required=not bool(os.environ.get("RULINGS_REPO")))
    p.add_argument("--rulings-bin", default=os.environ.get("RULINGS_BIN", "rulings"))
    p.add_argument("--timeout", type=int, default=20)
    sub = p.add_subparsers(dest="cmd", required=True)

    r = sub.add_parser("read")
    r.add_argument("--approach", default="")
    r.add_argument("--limit", type=int, default=20)
    r.set_defaults(func=cmd_read)

    w = sub.add_parser("write")
    w.add_argument("--no-push", action="store_true")
    w.set_defaults(func=cmd_write)

    args = p.parse_args()
    try:
        args.func(args)
    except Exception as exc:
        sys.stderr.write(f"rulings_bridge: {exc}\n")
        sys.exit(1)


if __name__ == "__main__":
    main()
