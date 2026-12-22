#!/usr/bin/env bash
set -euo pipefail

python3 -c '
import json, os, re, sys

try:
    payload = json.load(sys.stdin)
except Exception:
    print(json.dumps({"decision": "allow"}))
    sys.exit(0)

tool = payload.get("toolCall") or {}
name = tool.get("name") or ""
args = tool.get("args") or {}

def emit(decision, reason=None):
    out = {"decision": decision}
    if reason:
        out["reason"] = reason
    print(json.dumps(out))
    sys.exit(0)

if name == "run_command":
    cmd = str(args.get("CommandLine") or "")
    if re.search(r"--no-verify\b", cmd):
        emit("deny", "Bypassing git hooks (--no-verify) is forbidden by repository guardrails.")
    if re.search(r"\bgit\s+push\b.*(--force\b|--force-with-lease\b|\s-f\b)", cmd):
        emit("deny", "Force-pushing is forbidden by repository guardrails.")
    emit("allow")

if name in ("edit_file", "write_file"):
    path = str(args.get("Path") or "").replace("\\", "/")
    cwd = str(payload.get("cwd") or "").replace("\\", "/").rstrip("/")
    rel = path
    if cwd and path.startswith(cwd + "/"):
        rel = path[len(cwd) + 1:]
    protected = (
        ".golangci.yml",
        "lefthook.yml",
        ".agents/hooks.json",
        "scripts/verify.sh",
        ".github/workflows/ci.yml",
        "spec/arch/ArchitecturePolicy.tla",
    )
    if rel in protected:
        emit("ask", f"Modifying guardrail configuration ({rel}) requires explicit user confirmation.")
    emit("allow")

emit("allow")
'
