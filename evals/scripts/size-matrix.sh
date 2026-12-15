#!/usr/bin/env bash
# Size the eval agent step to the matrix: set the current step's parallelism to
# the number of entries in evals.yaml so CI runs one parallel job per entry (job
# N runs entry N; see babystand.sh). Called from .buildkite/hooks/post-checkout
# by the agent step's first job, because parallelism can only be changed while
# the step is running. Runs on the bare hosted agent from the checkout root, so
# it fetches yq itself when the agent lacks it.
set -euo pipefail

# Always the file babystand.sh reads in CI: EVALS_CONFIG isn't forwarded into
# the eval container, so honouring it here would size the step from a
# different matrix than the one that runs.
MATRIX_FILE="evals/evals.yaml"
YQ_VERSION="v4.47.1"
# SHA-256 of yq_linux_amd64 for YQ_VERSION, from the release's checksums file.
YQ_SHA256="0fb28c6680193c41b364193d0c0fc4a03177aecde51cfc04d506b1517158c2fb"

if ! command -v yq >/dev/null 2>&1; then
    # This runs in a hook with the job's secrets in the environment, so only
    # run a binary whose checksum matches the pinned release.
    [[ "$(uname -s)-$(uname -m)" == "Linux-x86_64" ]] \
        || { echo "size-matrix: yq is missing and no pinned download for $(uname -s)-$(uname -m)" >&2; exit 1; }
    YQ_DIR="$(mktemp -d)"
    curl -fsSL "https://github.com/mikefarah/yq/releases/download/${YQ_VERSION}/yq_linux_amd64" \
        -o "$YQ_DIR/yq"
    echo "$YQ_SHA256  $YQ_DIR/yq" | sha256sum -c --quiet - \
        || { echo "size-matrix: yq download failed its checksum" >&2; exit 1; }
    chmod +x "$YQ_DIR/yq"
    export PATH="$YQ_DIR:$PATH"
fi

N="$(yq '.matrix | length' "$MATRIX_FILE")"
# An empty matrix still needs one job (babystand exits 0 on it).
if [[ "$N" -lt 1 ]]; then
    N=1
fi

buildkite-agent step update parallelism "$N"
echo "Set parallelism of step '${BUILDKITE_STEP_KEY:-current}' to $N"
