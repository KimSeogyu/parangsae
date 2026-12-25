#!/usr/bin/env bash
set -euo pipefail

python3 -c '
import json, os, re, shlex, sys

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

def strip_command_prefix(tokens):
    i = 0
    in_env = False
    while i < len(tokens):
        tok = tokens[i]
        if re.match(r"[A-Za-z_][A-Za-z0-9_]*=", tok):
            i += 1
        elif os.path.basename(tok) in ("env", "command"):
            in_env = os.path.basename(tok) == "env"
            i += 1
        elif in_env and (split := re.match(r"(?:-[0iv]*S|--split-string(?:=|$))(.*)", tok, re.DOTALL)):
            rest = tokens[i + 1:]
            command = split[1] or (rest.pop(0) if rest else "")
            tokens = tokens[:i] + shlex.split(command) + rest
        elif i > 0 and tok.startswith("-"):
            i += 2 if in_env and tok in ("-u", "--unset", "-C", "--chdir") else 1
        else:
            break
    return tokens[i:]

def check_git_segment(tokens):
    tokens = strip_command_prefix(tokens)
    if not tokens:
        return
    cmd = os.path.basename(tokens[0])
    if cmd != "git":
        return
    i = 1
    while i < len(tokens):
        tok = tokens[i]
        if tok == "-c" and i + 1 < len(tokens):
            if tokens[i + 1].lower().startswith("core.hookspath="):
                emit("deny", "Overriding core.hooksPath via git -c is forbidden by repository guardrails.")
            i += 2
            continue
        if tok.startswith("-c") and len(tok) > 2:
            if tok[2:].lower().startswith("core.hookspath="):
                emit("deny", "Overriding core.hooksPath via git -c is forbidden by repository guardrails.")
            i += 1
            continue
        if tok in ("-C", "--git-dir", "--work-tree", "--namespace", "--exec-path"):
            i += 2
            continue
        if tok.startswith("-"):
            i += 1
            continue
        break
    if i >= len(tokens):
        return
    sub = tokens[i]
    rest = tokens[i + 1:]

    if sub == "commit":
        value_flags = {"-m", "--message", "-F", "--file", "-c", "-C", "--author", "--date", "--template", "--trailer", "--cleanup", "--fixup", "--squash"}
        short_val_chars = set("mFcCt")
        j = 0
        while j < len(rest):
            t = rest[j]
            if t == "--":
                break
            if t == "--no-verify":
                emit("deny", "Bypassing git hooks (--no-verify) is forbidden by repository guardrails.")
            if t in value_flags:
                j += 2
                continue
            if any(t.startswith(f + "=") for f in ("--message", "--file", "--author", "--date", "--template", "--trailer", "--cleanup", "--fixup", "--squash")):
                j += 1
                continue
            if t.startswith("-") and not t.startswith("--"):
                flags = t[1:]
                k = 0
                consume_next = False
                while k < len(flags):
                    ch = flags[k]
                    if ch == "n":
                        emit("deny", "Bypassing git hooks (-n/--no-verify) is forbidden by repository guardrails.")
                    if ch in short_val_chars:
                        if k == len(flags) - 1:
                            consume_next = True
                        break
                    k += 1
                j += 2 if consume_next else 1
                continue
            j += 1
    elif sub == "push":
        if any(t.startswith("+") for t in rest):
            emit("deny", "Force-pushing (+ref) is forbidden by repository guardrails.")
        for t in rest:
            if t == "--":
                break
            if t in ("--no-verify", "--force", "--force-with-lease", "-f") or t.startswith("--force-with-lease="):
                if t == "--no-verify":
                    emit("deny", "Bypassing git hooks (--no-verify) is forbidden by repository guardrails.")
                emit("deny", "Force-pushing is forbidden by repository guardrails.")
            if t.startswith("-") and not t.startswith("--") and "f" in t[1:]:
                emit("deny", "Force-pushing is forbidden by repository guardrails.")
    elif sub == "config":
        read_flags = {"--get", "--get-all", "--get-regexp", "--get-urlmatch", "--list", "-l", "--show-origin", "--show-scope"}
        if any(t in read_flags for t in rest):
            return
        pos = [t for t in rest if not t.startswith("-")]
        if pos and pos[0].lower() == "core.hookspath":
            if len(pos) >= 2 and pos[1] == ".githooks":
                return
            emit("deny", "Disabling or redirecting core.hooksPath is forbidden (only .githooks is allowed).")

if name == "run_command":
    raw_cmd = str(args.get("CommandLine") or "")
    for seg in re.split(r"&&|\|\||;|\||\n", raw_cmd):
        seg = seg.strip()
        if not seg:
            continue
        try:
            check_git_segment(shlex.split(seg))
        except ValueError:
            if re.search(r"--no-verify\b", seg):
                emit("deny", "Bypassing git hooks (--no-verify) is forbidden by repository guardrails.")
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
            "scripts/build_release.sh",
            "scripts/check_go_comments.py",
            "scripts/agy-session-setup.sh",
            "scripts/agy-guardrails-pre.sh",
            "scripts/agy-guardrails-post.sh",
            "spec/arch/policy.json",
            "research/prereg/trials.jsonl",
        }
        if rel in protected or rel.startswith(("internal/archcheck/", ".github/", "internal/forward/keys/")):
            emit("ask", f"Modifying guardrail configuration ({rel}) requires explicit user confirmation.")
    emit("allow")

emit("allow")
'
