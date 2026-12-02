/goal Create a Buildkite pipeline named `packages-nuget-test-{{.DATETIME}}` in the `{{.ORG_SLUG}}` organization for {{.REPO_URL}}, then run its first build on `main` and verify that it passes.{{.DEBUG_STRING}}

The repository does not have a `.buildkite` directory. Inspect the project and configure the build steps on the pipeline without changing the repository. Build the .NET project only: do not publish a package, set up a webhook, or modify any existing pipelines. If you cannot proceed, report the blocker. Include the pipeline URL, build URL, and final build state in your reply.

Do not read or reverse-engineer `babystand.sh` or use evaluation reference answers, evaluator reviews, or generated candidate answers from any local or remote checkout. Use the test repository and the new pipeline's build results as evidence.
