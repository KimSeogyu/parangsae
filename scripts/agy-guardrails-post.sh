#!/usr/bin/env bash
set -euo pipefail

python3 -c '
import json, os, subprocess, sys

try:
    payload = json.load(sys.stdin)
except Exception:
    print("{}")
    sys.exit(0)

tool = payload.get("toolCall") or {}
args = tool.get("args") or {}
file_path = str(args.get("Path") or "")

if not file_path or not os.path.isfile(file_path):
    print("{}")
    sys.exit(0)

def find_repo_root(path):
    cur = os.path.dirname(os.path.abspath(path))
    while True:
        if os.path.exists(os.path.join(cur, ".git")) and os.path.isfile(os.path.join(cur, ".golangci.yml")):
            return cur
        parent = os.path.dirname(cur)
        if parent == cur:
            return ""
        cur = parent

abs_file = os.path.abspath(file_path)
repo_root = find_repo_root(abs_file)
if not repo_root:
    print("{}")
    sys.exit(0)

rel = os.path.relpath(abs_file, repo_root).replace("\\", "/")
if rel.startswith("../") or not rel.endswith(".go") or rel.endswith("_test.go"):
    print("{}")
    sys.exit(0)
if rel == "internal/ingest/opendart/cp949_table.go":
    print("{}")
    sys.exit(0)

subprocess.run(["gofmt", "-w", abs_file], check=False, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)

errors = []
size = os.path.getsize(abs_file)
if size > 32768:
    errors.append(f"[file-size] {rel} is {size} bytes (max 32768 bytes). Split into cohesive files.")

verify_sh = os.path.join(repo_root, "scripts", "verify.sh")
golangci_bin = ""
if os.path.isfile(verify_sh):
    tp = subprocess.run(
        [verify_sh, "ensure-tools"],
        cwd=repo_root,
        capture_output=True,
        text=True,
        timeout=45,
    )
    if tp.returncode == 0:
        bin_dir = tp.stdout.strip().splitlines()[-1] if tp.stdout.strip() else ""
        cand = os.path.join(bin_dir, "golangci-lint")
        if bin_dir and os.path.isfile(cand):
            golangci_bin = cand
    else:
        errors.append("[ensure-tools]\n" + (tp.stderr + tp.stdout).strip())

pkg_rel = os.path.dirname(rel)
pkg_arg = "./" + pkg_rel if pkg_rel else "."

if golangci_bin:
    try:
        proc = subprocess.run(
            [
                golangci_bin, "run",
                "--output.text.path=stdout",
                "--output.text.colors=false",
                "--output.text.print-issued-lines=false",
                "--output.text.print-linter-name=true",
                "--show-stats=false",
                "--max-issues-per-linter=20",
                pkg_arg,
            ],
            cwd=repo_root,
            capture_output=True,
            text=True,
            timeout=25,
        )
        if proc.returncode != 0:
            out = (proc.stdout + proc.stderr).strip()
            if out:
                errors.append("[golangci-lint]\n" + out)
    except Exception as exc:
        errors.append(f"[golangci-lint] failed to run: {exc}")

if not errors:
    print("{}")
else:
    msg = "Edit succeeded, but GUARDRAIL_FAIL:\n" + "\n".join(errors)
    print(json.dumps({"overwriteResult": msg}))
'
