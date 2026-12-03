/goal Create a Buildkite pipeline named `{{.PIPELINE_NAME}}` in the `{{.ORG_SLUG}}` organization for {{.REPO_URL}}, run its first build on the repository's default branch, verify that it passes, and add a closing annotation to the passing build.{{.DEBUG_STRING}}

The repository is checked out in your current directory and does not have a `.buildkite` directory. Inspect the project and configure the build steps on the pipeline without changing the repository. The steps should build the project and run its tests. Do not publish anything, set up a webhook, or modify any existing pipelines. If you cannot proceed, report the blocker.

## The build environment

- Buildkite hosted Linux agents start from a minimal image. Language toolchains and many system packages, such as `less`, are not installed. Prefer running steps inside the project's official language container with the docker plugin (for example `node:20` or `maven:3.9-eclipse-temurin-17`), matching the versions the project's own CI uses.
- Commands run as root, including inside containers. Root ignores file permissions, so tests that expect permission errors fail as root. If the tests need a non-root user, create one in the step and run the tests as that user.
- Commands inside a docker plugin container, or run through `su`, use `sh` unless you invoke `bash` explicitly. Avoid bash-only options such as `set -o pipefail` under `sh`.
- Buildkite interpolates `$VAR` and `${VAR}` in pipeline YAML when the pipeline is uploaded. Write variables meant for the shell at runtime as `$$VAR`. `validate_pipeline` does not catch this.

## Finish with a closing annotation

Once a build passes, use `create_annotation` on that build with style `info` and context `onboarding-summary`. Write it in Markdown, in under 150 words, for someone opening this build page for the first time:

- What the pipeline does, one line per step.
- What you deliberately left out, such as deploys, publishing, or other workflows from the project's CI.
- Two or three next steps that suit this project, each with one link, chosen from:
  - Faster or larger hosted agents: https://buildkite.com/docs/pipelines/hosted-agents/linux
  - Running steps in parallel: https://buildkite.com/docs/pipelines/tutorials/parallel-builds
  - Test Engine and test splitting: https://buildkite.com/docs/test-engine/test-splitting
  - Dynamic pipelines: https://buildkite.com/docs/pipelines/configure/dynamic-pipelines
  - Building on every push and pull request: https://buildkite.com/docs/pipelines/source-control/github

Do not annotate a failed build. Include the pipeline URL, build URL, and final build state in your reply.

Do not read or reverse-engineer `babystand.sh` or use evaluation reference answers, evaluator reviews, or generated candidate answers from any local or remote checkout. Use the repository and the new pipeline's build results as evidence.
