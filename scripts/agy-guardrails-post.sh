#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"

python3 -c '
import json, os, subprocess, sys

script_dir = sys.argv[1]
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
if rel.startswith("../") or not rel.endswith(".go"):
    print("{}")
    sys.exit(0)

is_cp949 = rel == "internal/ingest/opendart/cp949_table.go"
is_test = rel.endswith("_test.go")

scanner_dir = os.path.join(repo_root, "scripts")
if not os.path.isfile(os.path.join(scanner_dir, "check_go_comments.py")):
    scanner_dir = script_dir
sys.dont_write_bytecode = True
sys.path.insert(0, scanner_dir)
from check_go_comments import is_scope_b_path, scan_go_comments_for_path

verify_sh = os.path.join(repo_root, "scripts", "verify.sh")
golangci_bin = ""
errors = []

if not is_cp949 and os.path.isfile(verify_sh):
    tp = subprocess.run(
        [verify_sh, "ensure-golangci-lint"],
        cwd=repo_root,
        capture_output=True,
        text=True,
        timeout=45,
    )
    if tp.returncode == 0:
        cand = tp.stdout.strip().splitlines()[-1] if tp.stdout.strip() else ""
        if cand and os.path.isfile(cand):
            golangci_bin = cand
    else:
        errors.append("[ensure-golangci-lint]\n" + (tp.stderr + tp.stdout).strip())

if not is_cp949:
    if golangci_bin:
        subprocess.run([golangci_bin, "fmt", abs_file], cwd=repo_root, check=False, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    else:
        subprocess.run(["gofmt", "-w", abs_file], check=False, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)

try:
    with open(abs_file, "r", encoding="utf-8") as fp:
        src = fp.read()
    comment_hits = scan_go_comments_for_path(src, rel)
    if comment_hits:
        rule = "doc_comments_only" if is_scope_b_path(rel) else "zero_comments"
        lines = [f"{rel}:{ln} [{rule}] {msg}" for ln, msg in comment_hits[:20]]
        errors.append("\n".join(lines))
except OSError as exc:
    errors.append(f"[zero_comments] failed to read {rel}: {exc}")

if not is_test and not is_cp949:
    size = os.path.getsize(abs_file)
    if size > 32768:
        errors.append(f"[file-size] {rel} is {size} bytes (max 32768 bytes). Split into cohesive files.")

if not is_cp949 and golangci_bin:
    pkg_rel = os.path.dirname(rel)
    pkg_arg = "./" + pkg_rel if pkg_rel else "."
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
' "$SCRIPT_DIR"
