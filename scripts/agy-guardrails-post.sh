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
cwd = str(payload.get("cwd") or "")

if not file_path or not cwd or not os.path.isfile(file_path):
    print("{}")
    sys.exit(0)

abs_file = os.path.abspath(file_path)
abs_cwd = os.path.abspath(cwd)
try:
    rel = os.path.relpath(abs_file, abs_cwd).replace("\\", "/")
except ValueError:
    print("{}")
    sys.exit(0)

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

pkg_rel = os.path.dirname(rel)
pkg_arg = "./" + pkg_rel if pkg_rel else "."

try:
    proc = subprocess.run(
        [
            "golangci-lint", "run",
            "--output.text.path=stdout",
            "--output.text.colors=false",
            "--output.text.print-issued-lines=false",
            "--output.text.print-linter-name=true",
            "--show-stats=false",
            "--max-issues-per-linter=20",
            pkg_arg,
        ],
        cwd=abs_cwd,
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
