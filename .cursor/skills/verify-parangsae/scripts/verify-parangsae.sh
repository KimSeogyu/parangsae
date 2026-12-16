#!/usr/bin/env bash
set -euo pipefail

# Executable verification harness for parangsae user-facing CLI binaries.
# Keeps scratch state in /tmp/parangsae-verify-<RUN_ID>/scratch and proof
# artifacts in /tmp/parangsae-verify-<RUN_ID>/evidence so cleanup never eats proof.

REPO_ROOT="$(git rev-parse --show-toplevel 2>/dev/null || pwd)"
RUN_ID="${PARANGSAE_VERIFY_RUN_ID:-default}"
RUN_DIR="/tmp/parangsae-verify-${RUN_ID}"
SCRATCH_DIR="${RUN_DIR}/scratch"
EVIDENCE_DIR="${RUN_DIR}/evidence"
TARGET_DIR="${CARGO_TARGET_DIR:-${REPO_ROOT}/target}"
BIN_DIR="${TARGET_DIR}/debug"

BINS=(
	"paper_replay"
	"pm_carry_batch"
	"parangsae-collect"
	"xtask"
)

usage() {
	cat <<'EOF'
Usage: verify-parangsae.sh <launch|doctor|drive|cleanup> [args...]

Environment:
  PARANGSAE_VERIFY_RUN_ID   Isolates scratch and evidence dirs (default: default)
  CARGO_TARGET_DIR          Overrides target dir for compiled binaries

Commands:
  launch                        Build the 4 CLI binaries and prepare isolated dirs
  doctor                        Read-only check of binaries, HEAD match, fixtures, and dirs
  drive <label> -- <cmd...>     Run a command, capture cmd/stdout/stderr/exit_code in evidence
  cleanup                       Remove scratch dir only; keep evidence dir intact
EOF
}

run_cargo_build() {
	local cmd=(
		cargo build --locked
		-p parangsae-backtest --bin paper_replay --bin pm_carry_batch
		-p parangsae-collector --bin parangsae-collect
		-p xtask --bin xtask
	)
	if command -v sto-heavy >/dev/null 2>&1; then
		sto-heavy -- "${cmd[@]}"
	else
		"${cmd[@]}"
	fi
}

cmd_launch() {
	mkdir -p "${SCRATCH_DIR}" "${EVIDENCE_DIR}"
	(cd "${REPO_ROOT}" && run_cargo_build)
	git -C "${REPO_ROOT}" rev-parse HEAD > "${RUN_DIR}/.build-head"
	printf 'READY\n'
	printf 'repo_root=%s\n' "${REPO_ROOT}"
	printf 'bin_dir=%s\n' "${BIN_DIR}"
	printf 'scratch_dir=%s\n' "${SCRATCH_DIR}"
	printf 'evidence_dir=%s\n' "${EVIDENCE_DIR}"
	printf 'head=%s\n' "$(cat "${RUN_DIR}/.build-head")"
}

cmd_doctor() {
	local fail=0
	local current_head
	current_head="$(git -C "${REPO_ROOT}" rev-parse HEAD)"

	printf 'repo_root=%s\n' "${REPO_ROOT}"
	printf 'bin_dir=%s\n' "${BIN_DIR}"
	printf 'scratch_dir=%s\n' "${SCRATCH_DIR}"
	printf 'evidence_dir=%s\n' "${EVIDENCE_DIR}"
	printf 'git_head=%s\n' "${current_head}"

	if [[ ! -d "${SCRATCH_DIR}" || ! -d "${EVIDENCE_DIR}" ]]; then
		printf 'ERROR: run directories missing; run launch first\n' >&2
		fail=1
	fi

	if [[ -f "${RUN_DIR}/.build-head" ]]; then
		local built_head
		built_head="$(cat "${RUN_DIR}/.build-head")"
		printf 'built_head=%s\n' "${built_head}"
		if [[ "${built_head}" != "${current_head}" ]]; then
			printf 'ERROR: binaries built at %s, current HEAD is %s; rerun launch\n' "${built_head}" "${current_head}" >&2
			fail=1
		fi
	else
		printf 'ERROR: .build-head missing; run launch first\n' >&2
		fail=1
	fi

	for bin in "${BINS[@]}"; do
		if [[ -x "${BIN_DIR}/${bin}" ]]; then
			printf 'bin_%s=ok\n' "${bin}"
		else
			printf 'ERROR: missing executable %s/%s\n' "${BIN_DIR}" "${bin}" >&2
			fail=1
		fi
	done

	if [[ -f "${REPO_ROOT}/fixtures/backtest/paper-replay/full-fill.json" ]]; then
		printf 'fixture_paper_replay=ok\n'
	else
		printf 'ERROR: missing fixtures/backtest/paper-replay/full-fill.json\n' >&2
		fail=1
	fi

	if [[ -f "${REPO_ROOT}/data/manifest/objects.jsonl" ]]; then
		printf 'local_data_dir=present\n'
	else
		printf 'local_data_dir=absent\n'
	fi

	if (( fail != 0 )); then
		printf 'DOCTOR_FAIL\n' >&2
		exit 1
	fi
	printf 'DOCTOR_OK\n'
}

cmd_drive() {
	if (( $# < 3 )); then
		printf 'ERROR: drive requires <label> -- <cmd...>\n' >&2
		exit 2
	fi
	local label="$1"
	shift
	if [[ "$1" != "--" ]]; then
		printf 'ERROR: expected -- after label\n' >&2
		exit 2
	fi
	shift

	if [[ ! "${label}" =~ ^[A-Za-z0-9._-]+$ ]]; then
		printf 'ERROR: invalid evidence label: %s\n' "${label}" >&2
		exit 2
	fi

	local out_dir="${EVIDENCE_DIR}/${label}"
	mkdir -p "${out_dir}"

	{
		printf 'timestamp_utc=%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
		printf 'cwd=%s\n' "${REPO_ROOT}"
		printf 'head=%s\n' "$(git -C "${REPO_ROOT}" rev-parse HEAD)"
		printf 'command='
		printf '%q ' "$@"
		printf '\n'
	} > "${out_dir}/meta.txt"

	local rc=0
	set +e
	(
		cd "${REPO_ROOT}"
		PATH="${BIN_DIR}:${PATH}" "$@"
	) > "${out_dir}/stdout.txt" 2> "${out_dir}/stderr.txt"
	rc=$?
	set -e

	printf '%d\n' "${rc}" > "${out_dir}/exit_code.txt"
	printf 'evidence_dir=%s\n' "${out_dir}"
	printf 'exit_code=%d\n' "${rc}"
	return "${rc}"
}

cmd_cleanup() {
	case "${SCRATCH_DIR}" in
		/tmp/parangsae-verify-*/scratch)
			rm -rf "${SCRATCH_DIR}"
			printf 'cleaned_scratch=%s\n' "${SCRATCH_DIR}"
			printf 'preserved_evidence=%s\n' "${EVIDENCE_DIR}"
			;;
		*)
			printf 'ERROR: refusing to remove unexpected scratch path: %s\n' "${SCRATCH_DIR}" >&2
			exit 1
			;;
	esac
}

if (( $# < 1 )); then
	usage
	exit 2
fi

sub="$1"
shift
case "${sub}" in
	launch) cmd_launch "$@" ;;
	doctor) cmd_doctor "$@" ;;
	drive) cmd_drive "$@" ;;
	cleanup) cmd_cleanup "$@" ;;
	-h|--help) usage ;;
	*)
		printf 'ERROR: unknown subcommand: %s\n' "${sub}" >&2
		usage >&2
		exit 2
		;;
esac
