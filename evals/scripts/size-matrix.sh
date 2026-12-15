#!/usr/bin/env bash
# Size the eval agent step to the matrix: set the current step's parallelism to
# the number of entries in evals.yaml so CI runs one parallel job per entry (job
# N runs entry N; see babystand.sh). Called from .buildkite/hooks/post-checkout
# by the agent step's first job, because parallelism can only be changed while
# the step is running. Runs on the bare hosted agent from the checkout root, so
# it fetches yq itself when the agent lacks it.
set -euo pipefail

EVALS_CONFIG="${EVALS_CONFIG:-evals/evals.yaml}"
YQ_VERSION="v4.47.1"

if ! command -v yq >/dev/null 2>&1; then
    YQ_DIR="$(mktemp -d)"
    curl -fsSL "https://github.com/mikefarah/yq/releases/download/${YQ_VERSION}/yq_linux_amd64" \
        -o "$YQ_DIR/yq"
    chmod +x "$YQ_DIR/yq"
    export PATH="$YQ_DIR:$PATH"
fi

N="$(yq '.matrix | length' "$EVALS_CONFIG")"
# An empty matrix still needs one job (babystand exits 0 on it).
if [[ "$N" -lt 1 ]]; then
    N=1
fi

buildkite-agent step update parallelism "$N"
echo "Set parallelism of step '${BUILDKITE_STEP_KEY:-current}' to $N"
