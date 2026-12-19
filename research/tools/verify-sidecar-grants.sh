#!/usr/bin/env bash
set -euo pipefail

if [[ $# -ne 1 ]]; then
  echo "usage: verify-sidecar-grants.sh <sidecar.json>" >&2
  exit 2
fi

FILE="$1"
if [[ ! -f "${FILE}" ]]; then
  echo "FAIL: file not found: ${FILE}" >&2
  exit 1
fi

ERR=0
fail() {
  echo "FAIL [${FILE}]: $1" >&2
  ERR=1
}

if ! jq empty "${FILE}" >/dev/null 2>&1; then
  echo "FAIL [${FILE}]: invalid JSON" >&2
  exit 1
fi

BUILTIN="$(jq -r '.builtin // ""' "${FILE}")"
if [[ "${BUILTIN}" != "schedule" ]]; then
  fail "builtin must be 'schedule', got '${BUILTIN}'"
fi

RESTART="$(jq -r '.restart_policy // ""' "${FILE}")"
if [[ "${RESTART}" != "always" ]]; then
  fail "restart_policy must be 'always', got '${RESTART}'"
fi

DISPLAY_NAME="$(jq -r '.display_name // ""' "${FILE}")"
if [[ -z "${DISPLAY_NAME}" ]]; then
  fail "display_name must be non-empty"
fi

NON_SNAKE="$(jq -r 'keys[] | select(test("^[a-z][a-z0-9_]*$") | not)' "${FILE}")"
if [[ -n "${NON_SNAKE}" ]]; then
  fail "non-snake_case top-level keys: ${NON_SNAKE}"
fi

CRON="$(jq -r '.args[0] // ""' "${FILE}")"
if [[ "${CRON}" != CRON_TZ=Asia/Seoul\ * ]]; then
  fail "args[0] must start with 'CRON_TZ=Asia/Seoul ', got '${CRON}'"
fi

ARGS_OK="$(jq -r '
  (.args | length) >= 5 and
  (
    (.args[1] == "agentapi" and .args[2] == "new-conversation") or
    (.args[1] == "--reuse-conversation" and .args[2] == "agentapi" and .args[3] == "new-conversation")
  ) and
  (.args[:-1] | index("--") != null)
' "${FILE}")"
if [[ "${ARGS_OK}" != "true" ]]; then
  fail "args must match [CRON_TZ=..., (--reuse-conversation)?, agentapi, new-conversation, ..., --, <prompt>]"
fi

WILDCARDS="$(jq -r '
  (.agent_permissions.access_grants // [])[] |
  select(. == "command(*)" or . == "read_file(*)" or . == "read_file(/)" or . == "write_file(*)" or . == "mcp(*)" or . == "read_url(*)" or . == "allow(*)")
' "${FILE}")"
if [[ -n "${WILDCARDS}" ]]; then
  fail "wildcard access_grants forbidden: ${WILDCARDS}"
fi

PROMPT="$(jq -r '.args[-1] // ""' "${FILE}")"
GRANTS="$(jq -r '(.agent_permissions.access_grants // [])[]' "${FILE}")"

while IFS= read -r script_path; do
  [[ -z "${script_path}" ]] && continue
  if [[ ! -f "${script_path}" || ! -x "${script_path}" ]]; then
    fail "prompt references missing or non-executable script: ${script_path}"
  fi
  if ! grep -Fq "command(${script_path})" <<< "${GRANTS}"; then
    fail "missing access_grant command(${script_path}) for script referenced in prompt"
  fi
done < <(grep -oE '/home/agent/[A-Za-z0-9._/-]+/(run-[A-Za-z0-9._-]+\.sh|paced-read|sync)' <<< "${PROMPT}" | sort -u || true)

if grep -Fq '/home/agent/oreilly-reader/data/read.count' <<< "${PROMPT}"; then
  if grep -Eiq '(write|reset|update|set).*(read\.count)|read\.count.*(to 0|reset|update|write)|write_file' <<< "${PROMPT}"; then
    if ! grep -Fq 'write_file(/home/agent/oreilly-reader/data/read.count)' <<< "${GRANTS}"; then
      fail "missing access_grant write_file(/home/agent/oreilly-reader/data/read.count)"
    fi
  fi
fi

while IFS= read -r rm_cmd; do
  [[ -z "${rm_cmd}" ]] && continue
  if ! grep -Fq "command(${rm_cmd})" <<< "${GRANTS}"; then
    fail "missing access_grant command(${rm_cmd}) for rm -f command referenced in prompt"
  fi
done < <(grep -oE 'rm -f /home/agent/[A-Za-z0-9._/-]+' <<< "${PROMPT}" | sort -u || true)

if [[ ${ERR} -ne 0 ]]; then
  exit 1
fi

echo "PASS [${FILE}]: ${DISPLAY_NAME}"
