#!/usr/bin/env python3
import os
import re
import sys

TOOL_DIRECTIVE = re.compile(
    r"^(//([a-z][a-z0-9_-]*:|[/ \t]*(nolint\b|revive:(enable|disable)))|/[/*]line )"
    r"|(?m:^// Code generated .* DO NOT EDIT\.$)",
    re.ASCII,
)

ALLOWED_GO_DIRECTIVE = re.compile(r"^//go:(build|embed)(?:[ \t]|$)")

SCOPE_B_DIRS = {
    "fixed",
    "timeline",
    "instrument",
    "strategy",
    "data",
    "engine",
    "court",
    "report",
    "broker",
    "examples",
    "benchmarks",
}


def is_scope_b_path(rel_path: str) -> bool:
    rel = rel_path.replace("\\", "/")
    while rel.startswith("./"):
        rel = rel[2:]
    if not rel.endswith(".go") or rel.endswith("_test.go"):
        return False
    if "/" not in rel:
        return True
    top = rel.split("/", 1)[0]
    return top in SCOPE_B_DIRS


def is_exported(ident: str) -> bool:
    return bool(ident) and ident[0].isupper()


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
            i, line = _skip_quoted(src, i, line, '"')
            continue
        if ch == "`":
            i, line = _skip_raw_str(src, i, line)
            continue
        if ch == "'":
            i, line = _skip_quoted(src, i, line, "'")
            continue
        if ch == "/" and i + 1 < n:
            nxt = src[i + 1]
            if nxt == "/":
                start_line = line
                end = src.find("\n", i + 2)
                if end == -1:
                    end = n
                text = src[i:end]
                if not ALLOWED_GO_DIRECTIVE.match(text):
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


def _skip_quoted(src: str, i: int, line: int, quote: str) -> tuple[int, int]:
    n = len(src)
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
        if c == quote:
            break
    return i, line


def _skip_raw_str(src: str, i: int, line: int) -> tuple[int, int]:
    n = len(src)
    i += 1
    while i < n:
        c = src[i]
        if c == "\n":
            line += 1
        i += 1
        if c == "`":
            break
    return i, line


def _tokenize_go(src: str) -> tuple[list[tuple[str, str, int, int]], list[tuple[int, str]]]:
    tokens: list[tuple[str, str, int, int]] = []
    errors: list[tuple[int, str]] = []
    n = len(src)
    i = 0
    line = 1
    while i < n:
        ch = src[i]
        if ch == "\n":
            line += 1
            i += 1
            continue
        if ch in " \t\r\v\f":
            i += 1
            continue
        if ch == '"':
            start = i
            sl = line
            i, line = _skip_quoted(src, i, line, '"')
            tokens.append(("STR", src[start:i], sl, line))
            continue
        if ch == "`":
            start = i
            sl = line
            i, line = _skip_raw_str(src, i, line)
            tokens.append(("STR", src[start:i], sl, line))
            continue
        if ch == "'":
            start = i
            sl = line
            i, line = _skip_quoted(src, i, line, "'")
            tokens.append(("STR", src[start:i], sl, line))
            continue
        if ch == "/" and i + 1 < n:
            nxt = src[i + 1]
            if nxt == "/":
                end = src.find("\n", i + 2)
                if end == -1:
                    end = n
                text = src[i:end]
                kind = "DIRECTIVE" if ALLOWED_GO_DIRECTIVE.match(text) else "COMMENT"
                tokens.append((kind, text, line, line))
                i = end
                continue
            if nxt == "*":
                sl = line
                end = src.find("*/", i + 2)
                if end == -1:
                    errors.append((sl, "unclosed block comment"))
                    break
                line += src.count("\n", i, end + 2)
                tokens.append(("COMMENT", src[i : end + 2], sl, line))
                i = end + 2
                continue
        if ch.isalpha() or ch == "_":
            start = i
            i += 1
            while i < n and (src[i].isalnum() or src[i] == "_"):
                i += 1
            tokens.append(("IDENT", src[start:i], line, line))
            continue
        if ch.isdigit():
            start = i
            i += 1
            while i < n and (src[i].isalnum() or src[i] in "._"):
                i += 1
            tokens.append(("NUM", src[start:i], line, line))
            continue
        tokens.append(("PUNCT", ch, line, line))
        i += 1
    return tokens, errors


class _ScopeBParser:
    def __init__(self, tokens: list[tuple[str, str, int, int]]) -> None:
        self.raw = tokens
        self.code: list[tuple[str, str, int, int, int]] = []
        self.groups: dict[int, list[tuple[int, str]]] = {}
        self.violations: list[tuple[int, str]] = []
        self._build_groups()

    def _build_groups(self) -> None:
        cur_group: list[tuple[int, str, int]] = []
        last_code_end = 0
        last_item_end = 0
        for kind, text, sl, el in self.raw:
            if kind == "DIRECTIVE":
                if cur_group and sl > last_item_end + 1:
                    self._reject_group(cur_group)
                    cur_group = []
                last_item_end = el
                continue
            if kind == "COMMENT":
                if last_code_end == sl:
                    if cur_group:
                        self._reject_group(cur_group)
                        cur_group = []
                    self.violations.append((sl, f"disallowed non-doc comment: {text[:80]}"))
                    last_item_end = el
                    continue
                if cur_group and sl > last_item_end + 1:
                    self._reject_group(cur_group)
                    cur_group = []
                cur_group.append((sl, text, el))
                last_item_end = el
                continue
            code_idx = len(self.code)
            self.code.append((kind, text, sl, el, code_idx))
            if cur_group:
                if sl > last_item_end + 1:
                    self._reject_group(cur_group)
                else:
                    self.groups[code_idx] = [(l, t) for l, t, _ in cur_group]
                cur_group = []
            last_code_end = el
            last_item_end = el
        if cur_group:
            self._reject_group(cur_group)

    def _reject_group(self, grp: list[tuple[int, str, int]]) -> None:
        for sl, text, _ in grp:
            self.violations.append((sl, f"disallowed non-doc comment: {text[:80]}"))

    def allow_at(self, code_idx: int) -> None:
        directives = [(sl, text) for sl, text in self.groups.pop(code_idx, []) if TOOL_DIRECTIVE.search(text)]
        self.violations.extend((sl, f"disallowed non-doc comment: {text[:80]}") for sl, text in directives)

    def parse(self) -> list[tuple[int, str]]:
        i = 0
        n = len(self.code)
        while i < n:
            kind, text, _, _, idx = self.code[i]
            if kind != "IDENT":
                i += 1
                continue
            if text == "package":
                if i == 0:
                    self.allow_at(idx)
                i += 2
                continue
            if text == "import":
                i = self._skip_import(i + 1)
                continue
            if text == "func":
                i = self._parse_func(i)
                continue
            if text == "type":
                i = self._parse_type_decl(i)
                continue
            if text in ("const", "var"):
                i = self._parse_value_decl(i)
                continue
            i += 1
        for grp in self.groups.values():
            for sl, text in grp:
                self.violations.append((sl, f"disallowed non-doc comment: {text[:80]}"))
        self.violations.sort(key=lambda v: v[0])
        return self.violations

    def _tok(self, i: int) -> tuple[str, str, int, int, int]:
        return self.code[i]

    def _skip_parens(self, i: int, open_ch: str, close_ch: str) -> int:
        n = len(self.code)
        if i >= n or self.code[i][1] != open_ch:
            return i
        depth = 1
        i += 1
        while i < n and depth > 0:
            ch = self.code[i][1]
            if ch == open_ch:
                depth += 1
            elif ch == close_ch:
                depth -= 1
            i += 1
        return i

    def _skip_import(self, i: int) -> int:
        n = len(self.code)
        if i < n and self.code[i][1] == "(":
            return self._skip_parens(i, "(", ")")
        if i < n and self.code[i][0] in ("IDENT", "PUNCT") and self.code[i][1] in (".", "_"):
            i += 1
        if i < n and self.code[i][0] == "STR":
            i += 1
        return i

    def _parse_func(self, func_idx: int) -> int:
        n = len(self.code)
        i = func_idx + 1
        if i >= n:
            return i
        recv_exported = True
        if self.code[i][1] == "(":
            end_recv = self._skip_parens(i, "(", ")")
            recv_exported = self._receiver_is_exported(i + 1, end_recv - 1)
            i = end_recv
        if i < n and self.code[i][0] == "IDENT":
            if recv_exported and is_exported(self.code[i][1]):
                self.allow_at(self.code[func_idx][4])
            i += 1
        if i < n and self.code[i][1] == "[":
            i = self._skip_parens(i, "[", "]")
        if i < n and self.code[i][1] == "(":
            i = self._skip_parens(i, "(", ")")
        return self._skip_func_signature_and_body(i)

    def _receiver_is_exported(self, start: int, end: int) -> bool:
        idents: list[str] = []
        bracket_depth = 0
        for k in range(start, end):
            kind, text, _, _, _ = self.code[k]
            if text == "[":
                bracket_depth += 1
                continue
            if text == "]":
                bracket_depth -= 1
                continue
            if bracket_depth == 0 and kind == "IDENT":
                idents.append(text)
        if not idents:
            return False
        return is_exported(idents[-1])

    def _skip_func_signature_and_body(self, i: int) -> int:
        n = len(self.code)
        if i >= n:
            return i
        sig_line = self.code[i - 1][3]
        while i < n:
            kind, text, sl, _, _ = self.code[i]
            if text == "(":
                i = self._skip_parens(i, "(", ")")
                sig_line = self.code[i - 1][3]
                continue
            if text == "[":
                i = self._skip_parens(i, "[", "]")
                sig_line = self.code[i - 1][3]
                continue
            if text == "{":
                prev_text = self.code[i - 1][1] if i > 0 else ""
                if prev_text in ("struct", "interface"):
                    i = self._skip_parens(i, "{", "}")
                    sig_line = self.code[i - 1][3]
                    continue
                return self._skip_parens(i, "{", "}")
            if sl > sig_line and prev_stmt_ended(self.code[i - 1][1]):
                return i
            if text == ";":
                return i + 1
            sig_line = self.code[i][3]
            i += 1
        return i

    def _parse_type_decl(self, type_idx: int) -> int:
        n = len(self.code)
        i = type_idx + 1
        if i >= n:
            return i
        if self.code[i][1] == "(":
            if self._type_block_has_exported(i + 1):
                self.allow_at(self.code[type_idx][4])
            return self._parse_type_block(i + 1)
        if self.code[i][0] == "IDENT":
            if is_exported(self.code[i][1]):
                self.allow_at(self.code[type_idx][4])
            return self._parse_type_spec(i)
        return i

    def _type_block_has_exported(self, i: int) -> bool:
        n = len(self.code)
        paren = 1
        brace = 0
        bracket = 0
        at_start = True
        while i < n and paren > 0:
            kind, text, sl, _, _ = self.code[i]
            if paren == 1 and brace == 0 and bracket == 0 and at_start:
                if kind == "IDENT" and is_exported(text):
                    return True
                at_start = False
            if text == "(":
                paren += 1
            elif text == ")":
                paren -= 1
            elif text == "{":
                brace += 1
            elif text == "}":
                brace -= 1
            elif text == "[":
                bracket += 1
            elif text == "]":
                bracket -= 1
            if paren == 1 and brace == 0 and bracket == 0:
                if text == ";" or (i + 1 < n and self.code[i + 1][2] > self.code[i][3] and prev_stmt_ended(text)):
                    at_start = True
            i += 1
        return False

    def _parse_type_block(self, i: int) -> int:
        n = len(self.code)
        while i < n:
            if self.code[i][1] == ")":
                return i + 1
            if self.code[i][1] == ";":
                i += 1
                continue
            if self.code[i][0] == "IDENT":
                if is_exported(self.code[i][1]):
                    self.allow_at(self.code[i][4])
                i = self._parse_type_spec(i)
                continue
            i += 1
        return i

    def _parse_type_spec(self, i: int) -> int:
        n = len(self.code)
        if i >= n:
            return i
        i += 1
        if i < n and self.code[i][1] == "[":
            i = self._skip_parens(i, "[", "]")
        if i < n and self.code[i][1] == "=":
            i += 1
        return self._parse_type_expr(i)

    def _parse_type_expr(self, i: int) -> int:
        n = len(self.code)
        if i >= n:
            return i
        cur_line = self.code[i - 1][3]
        while i < n:
            kind, text, sl, el, _ = self.code[i]
            if text == ")" or text == ";":
                return i + 1 if text == ";" else i
            if sl > cur_line and prev_stmt_ended(self.code[i - 1][1]):
                return i
            if text == "struct" and i + 1 < n and self.code[i + 1][1] == "{":
                i = self._parse_struct_body(i + 2)
                cur_line = self.code[i - 1][3]
                continue
            if text == "interface" and i + 1 < n and self.code[i + 1][1] == "{":
                i = self._parse_iface_body(i + 2)
                cur_line = self.code[i - 1][3]
                continue
            if text == "(":
                i = self._skip_parens(i, "(", ")")
                cur_line = self.code[i - 1][3]
                continue
            if text == "[":
                i = self._skip_parens(i, "[", "]")
                cur_line = self.code[i - 1][3]
                continue
            if text == "{":
                i = self._skip_parens(i, "{", "}")
                cur_line = self.code[i - 1][3]
                continue
            cur_line = el
            i += 1
        return i

    def _parse_struct_body(self, i: int) -> int:
        n = len(self.code)
        while i < n:
            if self.code[i][1] == "}":
                return i + 1
            if self.code[i][1] == ";":
                i += 1
                continue
            if self._struct_field_is_exported(i):
                self.allow_at(self.code[i][4])
            i = self._skip_struct_field(i)
        return i

    def _struct_field_is_exported(self, i: int) -> bool:
        n = len(self.code)
        if i >= n:
            return False
        kind, text, sl, _, _ = self.code[i]
        if text == "*":
            return self._embedded_type_exported(i + 1)
        if kind != "IDENT":
            return False
        if i + 1 < n and self.code[i + 1][1] == "." and self.code[i + 1][2] == sl:
            return i + 2 < n and self.code[i + 2][0] == "IDENT" and is_exported(self.code[i + 2][1])
        if is_exported(text):
            return True
        k = i + 1
        while k + 1 < n and self.code[k][1] == "," and self.code[k + 1][0] == "IDENT":
            if is_exported(self.code[k + 1][1]):
                return True
            k += 2
        return False

    def _embedded_type_exported(self, i: int) -> bool:
        n = len(self.code)
        while i < n and self.code[i][1] in ("*", "("):
            i += 1
        if i >= n or self.code[i][0] != "IDENT":
            return False
        if i + 2 < n and self.code[i + 1][1] == "." and self.code[i + 2][0] == "IDENT":
            return is_exported(self.code[i + 2][1])
        return is_exported(self.code[i][1])

    def _skip_struct_field(self, i: int) -> int:
        n = len(self.code)
        cur_line = self.code[i][3]
        while i < n:
            _, text, sl, el, _ = self.code[i]
            if text == "}":
                return i
            if text == ";":
                return i + 1
            if sl > cur_line and prev_stmt_ended(self.code[i - 1][1]):
                return i
            if text == "struct" and i + 1 < n and self.code[i + 1][1] == "{":
                i = self._parse_struct_body(i + 2)
                cur_line = self.code[i - 1][3]
                continue
            if text == "interface" and i + 1 < n and self.code[i + 1][1] == "{":
                i = self._parse_iface_body(i + 2)
                cur_line = self.code[i - 1][3]
                continue
            if text in ("(", "[", "{"):
                close_ch = { "(": ")", "[": "]", "{": "}" }[text]
                i = self._skip_parens(i, text, close_ch)
                cur_line = self.code[i - 1][3]
                continue
            cur_line = el
            i += 1
        return i

    def _parse_iface_body(self, i: int) -> int:
        n = len(self.code)
        while i < n:
            if self.code[i][1] == "}":
                return i + 1
            if self.code[i][1] == ";":
                i += 1
                continue
            if self._iface_elem_is_exported(i):
                self.allow_at(self.code[i][4])
            i = self._skip_iface_elem(i)
        return i

    def _iface_elem_is_exported(self, i: int) -> bool:
        n = len(self.code)
        if i >= n or self.code[i][0] != "IDENT":
            return False
        if i + 2 < n and self.code[i + 1][1] == "." and self.code[i + 2][0] == "IDENT":
            return is_exported(self.code[i + 2][1])
        return is_exported(self.code[i][1])

    def _skip_iface_elem(self, i: int) -> int:
        n = len(self.code)
        cur_line = self.code[i][3]
        while i < n:
            _, text, sl, el, _ = self.code[i]
            if text == "}":
                return i
            if text == ";":
                return i + 1
            if sl > cur_line and prev_stmt_ended(self.code[i - 1][1]):
                return i
            if text in ("(", "[", "{"):
                close_ch = { "(": ")", "[": "]", "{": "}" }[text]
                i = self._skip_parens(i, text, close_ch)
                cur_line = self.code[i - 1][3]
                continue
            cur_line = el
            i += 1
        return i

    def _parse_value_decl(self, decl_idx: int) -> int:
        n = len(self.code)
        i = decl_idx + 1
        if i >= n:
            return i
        if self.code[i][1] == "(":
            if self._value_block_has_exported(i + 1):
                self.allow_at(self.code[decl_idx][4])
            return self._parse_value_block(i + 1)
        if self._value_spec_has_exported(i):
            self.allow_at(self.code[decl_idx][4])
        return self._parse_value_spec(i)

    def _value_block_has_exported(self, i: int) -> bool:
        n = len(self.code)
        paren = 1
        brace = 0
        bracket = 0
        at_start = True
        while i < n and paren > 0:
            kind, text, _, _, _ = self.code[i]
            if paren == 1 and brace == 0 and bracket == 0 and at_start:
                if self._value_spec_has_exported(i):
                    return True
                at_start = False
            if text == "(":
                paren += 1
            elif text == ")":
                paren -= 1
            elif text == "{":
                brace += 1
            elif text == "}":
                brace -= 1
            elif text == "[":
                bracket += 1
            elif text == "]":
                bracket -= 1
            if paren == 1 and brace == 0 and bracket == 0:
                if text == ";" or (i + 1 < n and self.code[i + 1][2] > self.code[i][3] and prev_stmt_ended(text)):
                    at_start = True
            i += 1
        return False

    def _value_spec_has_exported(self, i: int) -> bool:
        n = len(self.code)
        if i >= n or self.code[i][0] != "IDENT":
            return False
        if is_exported(self.code[i][1]):
            return True
        k = i + 1
        while k + 1 < n and self.code[k][1] == "," and self.code[k + 1][0] == "IDENT":
            if is_exported(self.code[k + 1][1]):
                return True
            k += 2
        return False

    def _parse_value_block(self, i: int) -> int:
        n = len(self.code)
        while i < n:
            if self.code[i][1] == ")":
                return i + 1
            if self.code[i][1] == ";":
                i += 1
                continue
            if self.code[i][0] == "IDENT":
                if self._value_spec_has_exported(i):
                    self.allow_at(self.code[i][4])
                i = self._parse_value_spec(i)
                continue
            i += 1
        return i

    def _parse_value_spec(self, i: int) -> int:
        n = len(self.code)
        if i >= n:
            return i
        cur_line = self.code[i][3]
        i += 1
        while i + 1 < n and self.code[i][1] == "," and self.code[i + 1][0] == "IDENT":
            cur_line = self.code[i + 1][3]
            i += 2
        while i < n:
            _, text, sl, el, _ = self.code[i]
            if text == ")" or text == ";":
                return i + 1 if text == ";" else i
            if sl > cur_line and prev_stmt_ended(self.code[i - 1][1]):
                return i
            if text == "=":
                return self._skip_value_init(i + 1)
            if text == "struct" and i + 1 < n and self.code[i + 1][1] == "{":
                i = self._parse_struct_body(i + 2)
                cur_line = self.code[i - 1][3]
                continue
            if text == "interface" and i + 1 < n and self.code[i + 1][1] == "{":
                i = self._parse_iface_body(i + 2)
                cur_line = self.code[i - 1][3]
                continue
            if text in ("(", "[", "{"):
                close_ch = { "(": ")", "[": "]", "{": "}" }[text]
                i = self._skip_parens(i, text, close_ch)
                cur_line = self.code[i - 1][3]
                continue
            cur_line = el
            i += 1
        return i

    def _skip_value_init(self, i: int) -> int:
        n = len(self.code)
        cur_line = self.code[i - 1][3]
        while i < n:
            _, text, sl, el, _ = self.code[i]
            if text == ")" or text == ";":
                return i + 1 if text == ";" else i
            if sl > cur_line and prev_stmt_ended(self.code[i - 1][1]):
                return i
            if text in ("(", "[", "{"):
                close_ch = { "(": ")", "[": "]", "{": "}" }[text]
                i = self._skip_parens(i, text, close_ch)
                cur_line = self.code[i - 1][3]
                continue
            cur_line = el
            i += 1
        return i


def prev_stmt_ended(tok: str) -> bool:
    if tok in (")", "]", "}", "++", "--"):
        return True
    if tok in (",", ".", "=", "+", "-", "*", "/", "%", "&", "|", "^", "<", ">", "!", ":", "(", "[", "{", ";"):
        return False
    return True


def scan_go_comments_for_path(src: str, rel_path: str) -> list[tuple[int, str]]:
    if not is_scope_b_path(rel_path):
        return scan_go_comments(src)
    tokens, errors = _tokenize_go(src)
    if errors:
        return errors
    return _ScopeBParser(tokens).parse()


def _find_repo_root(path: str) -> str:
    cur = os.path.dirname(os.path.abspath(path))
    while True:
        if os.path.isfile(os.path.join(cur, "go.mod")):
            return cur
        parent = os.path.dirname(cur)
        if parent == cur:
            return ""
        cur = parent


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
        rel = path
        if os.path.isabs(path):
            root = _find_repo_root(path)
            if root:
                rel = os.path.relpath(path, root).replace("\\", "/")
        rule = "doc_comments_only" if is_scope_b_path(rel) else "zero_comments"
        for line_no, msg in scan_go_comments_for_path(src, rel):
            print(f"{path}:{line_no} [{rule}] {msg}", file=sys.stderr)
            failed = True
    return 1 if failed else 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
