#!/bin/bash
# resolve-fixture-job.sh <step_key> -- scenario.setup helper for the
# program-status fixture evals (see evals.yaml).
# resolve-fixture-job.sh --pin-only -- CI only: set the build-wide pin.
#
# Looks up the latest failed main-branch build of the
# program-status-eval-fixtures pipeline, which a weekly schedule rebuilds so a
# fresh build always sits inside the program-status retention window. The
# build is pinned so every entry, including both arms of a paired eval,
# diagnoses the same build even if a scheduled build finishes between entries.
# Then appends
#   JOB_URL=<build web_url>#<job id>
# to $SCENARIO_VARS_FILE for the job with the given step key whose state is
# failed or timed_out.
#
# Pin modes:
#   CI (BUILDKITE_JOB_ID set and buildkite-agent on PATH): each entry runs in
#     its own Buildkite job, so the pin is build meta-data with a single
#     writer: the agent step's first job runs --pin-only from
#     .buildkite/hooks/post-checkout before it adds the other parallel jobs.
#     Entry jobs only read the pin and fail if it is missing.
#   Local: a file in $TMPDIR keyed by DATETIME, shared by one babystand.sh run.
#
# Reads ORG_SLUG and the ambient BUILDKITE_API_TOKEN, plus DATETIME and
# SCENARIO_VARS_FILE (exported by babystand.sh for scenario.setup) when
# selecting a job.
set -euo pipefail

PIPELINE="program-status-eval-fixtures"

fail() { echo "resolve-fixture-job: $*" >&2; exit 1; }

STEP_KEY="${1:-}"
[[ -n "$STEP_KEY" ]] || fail "usage: resolve-fixture-job.sh <step_key> | --pin-only"
: "${ORG_SLUG:?}"
CI_MODE=false
if [[ -n "${BUILDKITE_JOB_ID:-}" ]] && command -v buildkite-agent >/dev/null 2>&1; then
    CI_MODE=true
    KEY="eval-fixture-pin:$PIPELINE:$ORG_SLUG"
fi

# Write then rename, so a failed write never leaves a partial pin behind.
write_pin() {
    local tmp
    tmp="$(mktemp "$PIN.XXXXXX")"
    printf '%s\n' "$1" > "$tmp"
    mv "$tmp" "$PIN"
}

resolve_build() {
    local url builds
    [[ -n "${BUILDKITE_API_TOKEN:-}" ]] || fail "BUILDKITE_API_TOKEN is unset or empty"
    url="https://api.buildkite.com/v2/organizations/$ORG_SLUG/pipelines/$PIPELINE/builds?branch=main&state=failed&per_page=1"
    builds="$(curl -fsS --max-time 30 -H "Authorization: Bearer $BUILDKITE_API_TOKEN" "$url")" \
        || fail "request failed: $url"
    # Program status is kept for 30 days: an older build (e.g. the schedule
    # stopped) would leave the program_status arm with nothing to read.
    BUILD="$(jq -c '.[0] // empty | select(.web_url != null and .finished_at != null
        and (.finished_at | sub("\\.[0-9]+Z$"; "Z") | fromdateiso8601) > now - 30 * 86400)' <<<"$builds")" \
        || fail "unexpected response from $url"
    [[ -n "$BUILD" ]] || fail "no failed build finished in the last 30 days: $url"
}

read_pin() {
    BUILD="$(buildkite-agent meta-data get "$KEY")" || fail "cannot read build meta-data '$KEY'"
    jq -e '.web_url | type == "string"' <<<"$BUILD" >/dev/null 2>&1 \
        || fail "build meta-data '$KEY' is not a valid pin"
}

# `meta-data exists` exits 0 when the key is set and 100 when it isn't; any
# other status is an error, which must not be mistaken for "no pin".
pin_exists() {
    local status=0
    buildkite-agent meta-data exists "$KEY" || status=$?
    case "$status" in
        0) return 0 ;;
        100) return 1 ;;
        *) fail "cannot check build meta-data '$KEY' (buildkite-agent exited $status)" ;;
    esac
}

if [[ "$STEP_KEY" == "--pin-only" ]]; then
    [[ "$CI_MODE" == true ]] || fail "--pin-only needs CI (BUILDKITE_JOB_ID and buildkite-agent)"
    # Keep an existing pin: a retried first job must not move the build that
    # already-running entry jobs diagnose.
    if pin_exists; then
        read_pin
        echo "resolve-fixture-job: keeping pinned build $(jq -r .number <<<"$BUILD")" >&2
        exit 0
    fi
    resolve_build
    BUILD="$(jq -c '{number, web_url, finished_at,
        jobs: [.jobs[]? | {id, step_key, state, retried}]}' <<<"$BUILD")" \
        || fail "cannot trim build JSON"
    buildkite-agent meta-data set "$KEY" "$BUILD" || fail "cannot set build meta-data '$KEY'"
    echo "resolve-fixture-job: pinned build $(jq -r .number <<<"$BUILD")" >&2
    exit 0
fi

: "${DATETIME:?}" "${SCENARIO_VARS_FILE:?}"
PIN="${TMPDIR:-/tmp}/$PIPELINE-$ORG_SLUG-$DATETIME.json"

if [[ "$CI_MODE" == true ]]; then
    # Entry jobs only read the pin, so every job in the build uses the one
    # build the first job pinned.
    pin_exists || fail "no fixture pin in build meta-data '$KEY'; the agent step's first job sets it (.buildkite/hooks/post-checkout)"
    read_pin
    write_pin "$BUILD"
elif [[ ! -s "$PIN" ]]; then
    resolve_build
    write_pin "$BUILD"
fi

JOB_URL="$(jq -r --arg key "$STEP_KEY" '
    .web_url as $build
    | [.jobs[]? | select(.step_key == $key and (.retried | not)
        and (.state == "failed" or .state == "timed_out"))]
    | if length == 1 then "\($build)#\(.[0].id)" else empty end' "$PIN")"
[[ -n "$JOB_URL" ]] \
    || fail "build $(jq -r '.number' "$PIN") has no single failed or timed_out job with step key '$STEP_KEY' (pinned in $PIN)"

echo "resolve-fixture-job: $STEP_KEY -> $JOB_URL" >&2
echo "JOB_URL=$JOB_URL" >> "$SCENARIO_VARS_FILE"
