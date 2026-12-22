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

def find_repo_root(path):
    cur = os.path.abspath(path)
    if not os.path.isdir(cur):
        cur = os.path.dirname(cur)
    while True:
        if os.path.exists(os.path.join(cur, ".git")):
            return cur
        parent = os.path.dirname(cur)
        if parent == cur:
            return ""
        cur = parent

if name == "run_command":
    cmd = str(args.get("CommandLine") or "")
    if re.search(r"--no-verify\b", cmd):
        emit("deny", "Bypassing git hooks (--no-verify) is forbidden by repository guardrails.")
    if re.search(r"\bgit\s+push\b.*(--force\b|--force-with-lease\b|\s-f\b)", cmd):
        emit("deny", "Force-pushing is forbidden by repository guardrails.")
    emit("allow")

if name in ("edit_file", "write_file"):
    path = str(args.get("Path") or "")
    if path:
        abs_path = os.path.abspath(path)
        repo_root = find_repo_root(abs_path)
        rel = os.path.relpath(abs_path, repo_root).replace("\\", "/") if repo_root else path.replace("\\", "/")
        protected = {
            ".golangci.yml",
            ".githooks/pre-commit",
            ".githooks/pre-push",
            ".agents/hooks.json",
            "scripts/verify.sh",
            "scripts/agy-session-setup.sh",
            "scripts/agy-guardrails-pre.sh",
            "scripts/agy-guardrails-post.sh",
            ".github/workflows/ci.yml",
            "spec/arch/ArchitecturePolicy.tla",
        }
        if rel in protected:
            emit("ask", f"Modifying guardrail configuration ({rel}) requires explicit user confirmation.")
    emit("allow")

emit("allow")
'
