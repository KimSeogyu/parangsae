#!/usr/bin/env bash
set -euo pipefail

python3 -c '
import json, os, subprocess, sys

try:
    payload = json.load(sys.stdin)
except Exception:
    print("{}")
    sys.exit(0)

candidates = []
cwd = payload.get("cwd") or ""
if cwd:
    candidates.append(cwd)
for wp in payload.get("workspacePaths") or []:
    if wp:
        candidates.append(wp)

def find_repo_root(start):
    cur = os.path.abspath(start)
    if os.path.isfile(cur):
        cur = os.path.dirname(cur)
    while True:
        if os.path.exists(os.path.join(cur, ".git")) and os.path.isfile(os.path.join(cur, "scripts", "verify.sh")):
            return cur
        parent = os.path.dirname(cur)
        if parent == cur:
            return ""
        cur = parent

repo_root = ""
for cand in candidates:
    repo_root = find_repo_root(cand)
    if repo_root:
        break

if not repo_root:
    print("{}")
    sys.exit(0)

proc = subprocess.run(
    [os.path.join(repo_root, "scripts", "verify.sh"), "setup"],
    cwd=repo_root,
    capture_output=True,
    text=True,
    timeout=110,
)
if proc.returncode == 0:
    print("{}")
    sys.exit(0)

err = (proc.stderr or proc.stdout or "unknown error").strip()
print(json.dumps({
    "injectSteps": [{
        "systemMessage": {
            "systemMessage": f"parangsae guardrail bootstrap failed: {err}"
        }
    }]
}))
'
