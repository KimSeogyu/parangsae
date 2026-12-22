#!/usr/bin/env python3
import sys


def scan_go_comments(src: str) -> list[tuple[int, str]]:
    violations: list[tuple[int, str]] = []
    n = len(src)
    i = 0
    line = 1
    while i < n:
        ch = src[i]
        if ch == "\n":
            line += 1
            i += 1
            continue
        if ch == '"':
            i += 1
            while i < n:
                c = src[i]
                if c == "\\":
                    if i + 1 < n and src[i + 1] == "\n":
                        line += 1
                    i += 2
                    continue
                if c == "\n":
                    line += 1
                    i += 1
                    break
                i += 1
                if c == '"':
                    break
            continue
        if ch == "`":
            i += 1
            while i < n:
                c = src[i]
                if c == "\n":
                    line += 1
                i += 1
                if c == "`":
                    break
            continue
        if ch == "'":
            i += 1
            while i < n:
                c = src[i]
                if c == "\\":
                    if i + 1 < n and src[i + 1] == "\n":
                        line += 1
                    i += 2
                    continue
                if c == "\n":
                    line += 1
                    i += 1
                    break
                i += 1
                if c == "'":
                    break
            continue
        if ch == "/" and i + 1 < n:
            nxt = src[i + 1]
            if nxt == "/":
                start_line = line
                end = src.find("\n", i + 2)
                if end == -1:
                    end = n
                text = src[i:end]
                if not text.startswith("//go:"):
                    violations.append((start_line, f"forbidden line comment: {text[:80]}"))
                i = end
                continue
            if nxt == "*":
                start_line = line
                end = src.find("*/", i + 2)
                if end == -1:
                    violations.append((start_line, "unclosed block comment"))
                    break
                line += src.count("\n", i, end + 2)
                violations.append((start_line, "forbidden block comment"))
                i = end + 2
                continue
        i += 1
    return violations


def main(argv: list[str]) -> int:
    if not argv:
        return 0
    failed = False
    for path in argv:
        try:
            with open(path, "r", encoding="utf-8") as fp:
                src = fp.read()
        except OSError as exc:
            print(f"{path}:1 [zero_comments] failed to read: {exc}", file=sys.stderr)
            failed = True
            continue
        for line_no, msg in scan_go_comments(src):
            print(f"{path}:{line_no} [zero_comments] {msg}", file=sys.stderr)
            failed = True
    return 1 if failed else 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
