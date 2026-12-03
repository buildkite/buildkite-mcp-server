/goal Create a Buildkite pipeline named `{{.PIPELINE_NAME}}` in the `{{.ORG_SLUG}}` organization for {{.REPO_URL}}, then run its first build on the repository's default branch and verify that it passes.{{.DEBUG_STRING}}

The repository is checked out in your current directory and does not have a `.buildkite` directory. Inspect the project and configure the build steps on the pipeline without changing the repository. The steps should build the project and run its tests. Do not publish anything, set up a webhook, or modify any existing pipelines. If you cannot proceed, report the blocker. Include the pipeline URL, build URL, and final build state in your reply.

Do not read or reverse-engineer `babystand.sh` or use evaluation reference answers, evaluator reviews, or generated candidate answers from any local or remote checkout. Use the repository and the new pipeline's build results as evidence.
