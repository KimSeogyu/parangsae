#!/usr/bin/env bash
set -euo pipefail

if [[ $# -ne 3 ]]; then
  echo "usage: verify-forward-freeze.sh <prereg.md> <data_out_dir> <module_dir>" >&2
  exit 2
fi

PREREG="$1"
OUT_DIR="$2"
MOD_DIR="$3"

for p in "${PREREG}" "${OUT_DIR}" "${MOD_DIR}"; do
  if [[ ! -e "${p}" ]]; then
    echo "FAIL: missing path ${p}" >&2
    exit 1
  fi
done

ERR=0
fail() {
  echo "FAIL: $1" >&2
  ERR=1
}

LEDGER="${OUT_DIR}/forward_ledger.jsonl"
if [[ ! -f "${LEDGER}" ]]; then
  echo "FAIL: missing ${LEDGER}" >&2
  exit 1
fi

ROW_COUNT="$(wc -l < "${LEDGER}" | tr -d ' ')"
if [[ "${ROW_COUNT}" -lt 1 ]]; then
  echo "FAIL: ${LEDGER} is empty" >&2
  exit 1
fi

LAST_ROW="$(tail -n 1 "${LEDGER}")"
AS_OF="$(jq -r '.as_of_date // ""' <<< "${LAST_ROW}")"
if [[ -z "${AS_OF}" ]]; then
  echo "FAIL: last ledger row missing as_of_date" >&2
  exit 1
fi

SNAP="${OUT_DIR}/latest_allocation_${AS_OF//-/_}.json"
if [[ ! -f "${SNAP}" ]]; then
  echo "FAIL: missing snapshot ${SNAP}" >&2
  exit 1
fi

if ! diff -u <(jq -S . <<< "${LAST_ROW}") <(jq -S . "${SNAP}") >/dev/null; then
  fail "ledger last row differs from ${SNAP}"
fi

TMP_SUMS="$(mktemp)"
trap 'rm -f "${TMP_SUMS}"' EXIT
(
  cd "${MOD_DIR}"
  LC_ALL=C find . -type f -name '*.go' | sed 's|^\./||' | LC_ALL=C sort | while IFS= read -r f; do
    h="$(sha256sum "${f}" | awk '{print $1}')"
    printf '%s:%s\n' "${f}" "${h}"
  done
) > "${TMP_SUMS}"

CALC_COMBINED="$(sha256sum "${TMP_SUMS}" | awk '{print $1}')"
SNAP_COMBINED="$(jq -r '.combined_source_sha256 // ""' "${SNAP}")"
if [[ -n "${SNAP_COMBINED}" && "${CALC_COMBINED}" != "${SNAP_COMBINED}" ]]; then
  fail "combined_source_sha256 mismatch: disk=${CALC_COMBINED} snapshot=${SNAP_COMBINED}"
fi

LEDGER_SHA="$(sha256sum "${LEDGER}" | awk '{print $1}')"
SNAP_SHA="$(sha256sum "${SNAP}" | awk '{print $1}')"

if ! grep -Fq "${CALC_COMBINED}" "${PREREG}"; then
  fail "prereg missing combined_source_sha256 ${CALC_COMBINED}"
fi
if ! grep -Fq "${LEDGER_SHA}" "${PREREG}"; then
  fail "prereg missing forward_ledger.jsonl sha256 ${LEDGER_SHA}"
fi
if ! grep -Fq "${SNAP_SHA}" "${PREREG}"; then
  fail "prereg missing snapshot sha256 ${SNAP_SHA}"
fi

PY_FILES="$(find "${MOD_DIR}" "${OUT_DIR}" -type f -name '*.py' 2>/dev/null || true)"
if [[ -n "${PY_FILES}" ]]; then
  fail "unexpected .py files found: ${PY_FILES}"
fi

if [[ ${ERR} -ne 0 ]]; then
  exit 1
fi

echo "PASS [${OUT_DIR}]: lines=${ROW_COUNT} as_of=${AS_OF} combined=${CALC_COMBINED:0:12} ledger=${LEDGER_SHA:0:12} snap=${SNAP_SHA:0:12}"
