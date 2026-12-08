#!/bin/bash
# resolve-fixture-job.sh <step_key> -- scenario.setup helper for the
# program-status fixture evals (see evals.yaml).
#
# Looks up the latest failed main-branch build of the
# program-status-eval-fixtures pipeline, which a weekly schedule rebuilds so a
# fresh build always sits inside the program-status retention window. The
# build is pinned for the whole babystand.sh run (keyed by DATETIME), so every
# entry in that run, including both arms of a paired eval, diagnoses the same
# build even if a scheduled build finishes between entries. Then appends
#   JOB_URL=<build web_url>#<job id>
# to $SCENARIO_VARS_FILE for the job with the given step key whose state is
# failed or timed_out.
#
# Reads ORG_SLUG, DATETIME and SCENARIO_VARS_FILE (exported by babystand.sh
# for scenario.setup) and the ambient BUILDKITE_API_TOKEN.
set -euo pipefail

PIPELINE="program-status-eval-fixtures"

fail() { echo "resolve-fixture-job: $*" >&2; exit 1; }

STEP_KEY="${1:-}"
[[ -n "$STEP_KEY" ]] || fail "usage: resolve-fixture-job.sh <step_key>"
[[ -n "${BUILDKITE_API_TOKEN:-}" ]] || fail "BUILDKITE_API_TOKEN is unset or empty"
: "${ORG_SLUG:?}" "${DATETIME:?}" "${SCENARIO_VARS_FILE:?}"

PIN="${TMPDIR:-/tmp}/$PIPELINE-$ORG_SLUG-$DATETIME.json"
if [[ ! -s "$PIN" ]]; then
    URL="https://api.buildkite.com/v2/organizations/$ORG_SLUG/pipelines/$PIPELINE/builds?branch=main&state=failed&per_page=1"
    BUILDS="$(curl -fsS --max-time 30 -H "Authorization: Bearer $BUILDKITE_API_TOKEN" "$URL")" \
        || fail "request failed: $URL"
    # Program status is kept for 30 days: an older build (e.g. the schedule
    # stopped) would leave the program_status arm with nothing to read.
    BUILD="$(jq -c '.[0] // empty | select(.web_url != null and .finished_at != null
        and (.finished_at | sub("\\.[0-9]+Z$"; "Z") | fromdateiso8601) > now - 30 * 86400)' <<<"$BUILDS")" \
        || fail "unexpected response from $URL"
    [[ -n "$BUILD" ]] || fail "no failed build finished in the last 30 days: $URL"
    # Write then rename, so a failed write never leaves a partial pin behind.
    TMP="$(mktemp "$PIN.XXXXXX")"
    printf '%s\n' "$BUILD" > "$TMP"
    mv "$TMP" "$PIN"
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
