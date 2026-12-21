# buildkite-mcp-server

[![Build status](https://badge.buildkite.com/79fefd75bc7f1898fb35249f7ebd8541a99beef6776e7da1b4.svg?branch=main)](https://buildkite.com/buildkite/buildkite-mcp-server)

> **[Model Context Protocol (MCP)](https://modelcontextprotocol.io/introduction) server exposing Buildkite data (pipelines, builds, jobs, tests) to AI tooling and editors.**

Full documentation is available at [buildkite.com/docs/apis/mcp-server](https://buildkite.com/docs/apis/mcp-server).

---

## Updating a Packages registry

`update_package_registry` is in the `packages` toolset (not `cache_registries`).
For example, to make a registry private and clear its description, pass:

```json
{"org_slug":"acme","registry_slug":"widgets","visibility":"private","description":null}
```

Supply at least one of `visibility` (exactly `public` or `private`), `name`,
`description`, `emoji`, `color`, or `oidc_policy`. Omitted fields stay unchanged.
Use `null` to clear `description`, `emoji`, `color`, or `oidc_policy`. To replace
the OIDC policy, pass a YAML string or a JSON array of policy statements. Setting
visibility alone does not change OIDC policy. Making a registry public can also
make its organization public. Renaming a registry can change its slug.

The tool returns the updated registry with its `public` boolean. It requires
`write_registries` and permission to edit the registry, and is excluded in
read-only and minimum-access modes.

## Reading queue insights

`get_cluster_queue_insights` is available in the `clusters` toolset, including read-only mode. It accepts `org_slug`, a cluster UUID in `cluster_id`, and a queue UUID in `queue_id` (not the queue key). It requires `read_clusters`, Cluster Insights entitlement, and the Queue Insights REST API feature enabled for the organisation.

By default, it returns current agent and job counts plus recent completions and wait times. The optional `include` parameter accepts a comma-separated list:

- `history`: the selected period's counts, completions and wait times.
- `history_comparison`: selected and previous history periods, plus change summaries. It does not also require `history`.
- `hourly_changes`: time-weighted average counts for the current window, yesterday and last week, with changes based on the last completed hour.

Each include works independently. `time_period` accepts `1h` (the default), `24h` or `7d`; it requires `history` or `history_comparison` and does not affect `hourly_changes`. The API validates options and access.

Hosts that support MCP Apps can display interactive charts for `history` and `history_comparison`. Set `view` to `activity` (the default) or `wait_times` to choose the initial tab. You can switch tabs without another request. For a `1h` comparison, the charts show both hours together. All hosts receive the same JSON text.

Current counts are snapshots; history counts use the last value per bucket; hourly averages can be fractional. Responses retain null values, timestamps, coverage and limitations. Null means unavailable, not zero. Check these fields before interpreting changes.

## Reading job diagnostics

`get_job_diagnostics` accepts `org_slug` and a job UUID in `job_id`. It is available in `builds` and `retries`, including read-only and minimum-access modes, and requires `read_builds` plus the Job Diagnostics feature enabled for the organization.

It returns job lifecycle and timings, retry policy, concurrency context and capacity requirements. The optional comma-separated `include` parameter accepts `auto`, `dependencies`, `errors`, `events`, `insights` and `guidance`; omit it to leave optional reads and guidance off. `auto` lets the API select evidence based on the job and availability. Explicit evidence includes can extend that selection. `guidance` adds server-provided findings and leads from the returned evidence without extra reads. Additional scopes, permissions, feature flags and entitlement determine which evidence is available; the API reports limitations per section.

To investigate a failed command, pass `include=errors` or `include=auto,errors`. Only an explicit `errors` request reads the job log for OSC error markers. `errors.items` contains the reports, with up to 4 KiB of log output for the last report. An empty list means the API found no reports. Without `read_build_logs`, the API returns `null` for `errors.items` and sets `errors.limitations.missing_scope` while preserving the other diagnostics.

The response preserves nulls, empty collections, resource references, limitations and retry-policy notes. Null evidence is not an observed empty result. Context is current rather than historical, dependency expansion and event selections are bounded, and queue insights do not establish why a particular job waited. Retry policy does not establish current retry eligibility. Read each guidance finding's evidence pointers, limits and next check; empty findings do not establish that the job is healthy.

Known response fields are decoded into SDK types. Error items, event details, retry matcher unions and unsupported evidence payloads retain their JSON values; unknown fields outside those payloads require an SDK update. Timestamps use the SDK's RFC 3339 formatting.

## Reading organization usage

`list_organization_usage` is in the `usage` toolset and requires `read_usages` plus permission to view the organization's usage. It accepts `org_slug`, a `resource` such as `managed_tests`, `hosted_jobs` or `artifact_storage`, optional inclusive `from` and `to` dates (`YYYY-MM-DD`, given together), `page`, and `per_page` (default 100, up to 500).

Each row is one UTC day of raw usage for the resource, split by pipeline, suite, registry, cluster or model where the resource records them. Rows are not billed amounts. Without dates, it returns the current billing period. The API returns not found until usage API access is enabled for the organization.

## Retrying builds with limited permissions

The `retries` toolset supports investigating failures and retrying jobs without
broader build-write access. It includes `list_builds`, `get_build`,
`wait_for_build`, `list_jobs`, `get_job`, `get_job_concurrency`, `get_job_diagnostics`, `search_logs`, `tail_logs`, `read_logs`,
`retry_job`, and `retry_failed_jobs`. It requires `read_builds`,
`read_build_logs`, and `retry_builds` scopes, not `write_builds`.

```bash
buildkite-mcp-server stdio --enabled-toolsets retries
```

`retry_failed_jobs` retries only infrastructure failures; use its `dry_run`
option to inspect the proposed retries without executing them. `retry_job`
retries a specific job. Both are mutating tools and are excluded by
`--read-only`. The toolset does not expose create, rebuild, cancel, or unblock
operations. Existing retry tools remain available in `builds`; selecting
`builds` or `all` still requires `write_builds` for the other mutations.

The Buildkite API must have the `RetryBuildsScope` feature enabled for the token
owner to accept `retry_builds`; existing `write_builds` tokens remain accepted.
Hosted MCP OAuth can select this toolset using `/mcp/x/retries` once the hosted
server adopts a release containing it. Selecting toolsets through request
headers does not change an existing token's OAuth scopes.

For library consumers, `WithDisabledToolsets` and the HTTP factory's disabled
toolsets exclude all members of those toolsets, even through overlapping
groups. For example, disabling `logs` also removes log tools from `retries`;
disabling `retries` removes its inspection and retry tools from other groups.

## Reading job concurrency context

`get_job_concurrency` accepts `org_slug` and a job UUID in `job_id`, requires
`read_builds`, and is available in `builds` and `retries`, including read-only
and minimum-access modes. It returns the concurrency group (UUID, key, custom
or step scope, nullable cluster UUID), the target's own limit, and stored state.
The group and limit can be null; a null cluster UUID means unclustered.

For a limited target, read a bounded set of active jobs ahead, ordered by
`scheduled_at`, `position`, and internal job ID, then leave out jobs the caller's
token cannot access. Return the rest without reading further to replace
omitted jobs.

The existing UI reads a bounded set and returns the list only if the viewer
can access every job; otherwise it returns 204 with no list. The REST response
instead returns the accessible subset.

Items retain job UUIDs, names, states, web links, pipeline names, build numbers,
and nullable `current_state_since`. Each item also includes its own
`concurrency_limit`, `concurrency_method` (`ordered` or `eager`), and
`priority.number`, including zero. The limit can be null; the method is null
when historical step data is absent. These are per-job settings, not a group-wide
limit or scheduler-effective priority. Only the first returned item may have a
timestamp, preserving existing UI behavior. Non-limited targets retain
configuration but return empty items.

The `jobs_ahead` response contains only `items`, `order`, `scope`, and `notice`.
Its scope is `subset_of_active_jobs_ahead_within_callers_scope_and_internal_limit`.
The server notice is preserved: "Submission order is not execution order. This
is not a complete list of jobs holding up this job because of concurrency limits;
an empty list does not establish that there are no blockers." The response provides
no group totals, pagination, full-group membership, or scheduling explanation.

Existing general job REST endpoints already expose job state, timestamps, and
recorded concurrency wait time; those fields are not a concurrency-context API
and do not identify the concurrency group or its active predecessors.

This tool depends on the phase 1 job concurrency REST endpoint being available.
It does not require reading logs or changing jobs.

---

## Managing agent trust policies

The `clusters` toolset includes agent trust policies by default. You need `manage_cluster` on the cluster, even for reads.

- `list_agent_trust_policies` and `get_agent_trust_policy` require `read_clusters`. Supply `org_slug` and `cluster_id`, then use a policy's UUID as `policy_id` for get or update. List accepts `per_page` and either `after` or `before` from the pagination links. Both reads accept `include_deleted` to inspect deleted policies and revocation progress.
- `create_agent_trust_policy` and `update_agent_trust_policy` require `write_clusters`. Create requires `name`, `oidc_issuer` and `oidc_subject`. Scope the subject to a specific repository, environment or branch. On update, omitted fields stay unchanged. Use `[]` to remove permissions and `null` to clear `oidc_claim_conditions` or `allowed_ip_addresses`.

Use a CEL expression in `oidc_claim_conditions` for additional claim checks, for example `claims.repository_owner_id == "123" && claims.ref == "refs/heads/main"`. A subject containing `*` requires a valid condition and at least one character other than whitespace or `*`.

Read-only mode excludes both writes. Minimum-access mode excludes all four tools. Set `enabled: false` to stop new registrations without disconnecting existing agents. The toolset cannot delete policies or revoke agent access.

## Configuring scoped cluster agent tokens

The `clusters` toolset includes `list_cluster_tokens`, `get_cluster_token`,
`create_cluster_token`, and `update_cluster_token`. Reads require `read_clusters`;
writes require `write_clusters` and are excluded by read-only mode. All four are
excluded by minimum-access mode. These are cluster **agent tokens**, not the API
access token used to authenticate MCP. The API enforces feature availability,
organization/cluster access, supported permissions, and queue validation.

List with `org_slug` and `cluster_id`, then use an item's `id` as `token_id`
for get/update. To create a token limited to running jobs and reading metrics
on one queue, call `create_cluster_token` with:

```json
{
  "org_slug": "acme",
  "cluster_id": "00000000-0000-4000-8000-000000000001",
  "description": "Limited agent pool",
  "permissions": ["run_jobs", "read_metrics"],
  "allow_all_queues": false,
  "allowed_queue_ids": ["00000000-0000-4000-8000-000000000002"]
}
```

`permissions` is a replacement allowlist, not an additive change. Omission uses
full permissions on create and preserves permissions on update; `[]` grants no
permission-controlled actions. Queue access grants no actions by itself.

Omitted queue settings default to all queues on create and preserve settings on
update. Restricted creation (`allow_all_queues: false`) requires an explicit
`allowed_queue_ids` list of REST queue UUIDs, not queue keys. `false` with `[]`
allows no queues. On update, `allowed_queue_ids: []` clears bindings without
changing `allow_all_queues`. To switch from restricted to all queues, explicitly
send `allow_all_queues: true` and `allowed_queue_ids: []`; `true` with nonempty IDs
is invalid. Explicit `null` is rejected, not treated as omission.

Create requires `description` and also accepts `allowed_ip_addresses` and an
RFC3339 `expires_at` at least 10 minutes in the future. Expiry cannot be updated.
Update accepts description and IP restriction changes; an empty IP restriction
string clears it. The API validates description values.

Only creation returns the token secret; treat that tool result as a credential.
List/get/update do not retrieve the secret. Permission and queue fields may be
absent when their API features are disabled; absence is not evidence of
unrestricted access. Queue changes affect **new agent registrations**, not
existing agents or jobs. Local synthetic HTTP tests cover these request and
readback contracts; deployed availability and permission enforcement require
separate verification. No token deletion or rotation tools are included.

---

## Configuring GitHub Actions pipelines

`create_pipeline` and `update_pipeline` accept GitHub `provider_settings`
and `branch_configuration`. Omit provider keys to use API defaults on create
or leave them unchanged on update. Explicit `false` is preserved. Set
`filter_condition` or `pull_request_branch_filter_configuration` to `null`
to clear them; an empty string is sent as an empty string. Set
`branch_configuration: null` on update to clear an existing branch filter.
On create, an omitted, null or empty branch filter uses the API's null default.
Full `get_pipeline` and `list_pipelines` responses preserve the supported
GitHub settings. go-buildkite response strings do not distinguish null from
empty, so do not reconstruct partial updates from readback.

Follow the [manual GitHub Actions setup](https://buildkite.com/docs/pipelines/migration/run-github-actions-workflows#add-a-github-actions-workflow-to-a-pipeline-configure-an-equivalent-pipeline-manually).
Keep branch-wide `skip_queued_branch_builds` and `cancel_running_branch_builds`
false to avoid skipping or cancelling sibling workflow builds. Use
`create_webhook: false`: provider settings do not provision a dedicated GitHub
Actions trigger or its webhook, and the existing webhook tools create
traditional repository webhooks. Server-side feature availability and token
permissions still apply; accepting settings does not prove workflow execution.

On create, supply nonblank `configuration` **or** an approved
`pipeline_template_uuid`, not both. On update, omit `pipeline_template_uuid`
to retain the assignment, supply a UUID to assign a template without
`configuration`, or send `null` to remove it. Removal can include replacement
`configuration`; the API enforces configuration requirements and organization
template policy. Full pipeline responses retain assigned UUIDs; go-buildkite
omits the field when the response assignment is null or absent.

Use `get_pipeline_github_webhook_processing`,
`enable_pipeline_github_webhook_processing`, and
`disable_pipeline_github_webhook_processing` to inspect or change traditional
GitHub webhook processing. These use GET/PUT/DELETE `github-webhooks`, not the
POST `webhook` creation endpoint. They do not delete repository webhooks or
change dedicated GitHub Actions triggers. Responses preserve `enabled` and
nullable `disabled_at` and `disabled_by` metadata; `disabled_by` is a user name.
All three require Full Access, a GitHub or GitHub Enterprise pipeline, and
organization enrollment in expanded webhook triggers. GET requires
`read_pipelines`; enable/disable require `write_pipelines` and are excluded in
read-only mode. A 404 can mean the controls are unavailable, not that the
pipeline is missing. API errors are returned without treating failure as a
disabled state.

These contracts are covered with local synthetic HTTP fixtures. Hosted
availability, permissions, persistence, and workflow execution require separate
verification; local success is not proof of deployed support. Dedicated GitHub
Actions trigger management is not included.

---

## Comparing builds

The read-only `compare_builds` tool in the `investigations` toolset answers questions such as “What changed since this build last worked on main?” Supply `org_slug`, `pipeline_slug`, and the target `build_number`. It selects the most recently created earlier build that is currently passed on the same pipeline and exact branch. It does not require that the baseline had already passed when the target started. Supply `baseline_build_number` to compare against a specific build in that pipeline instead, including a failed build or one on another branch.

The response identifies the baseline and selection rule, counts outcomes across all jobs, and returns up to 100 job comparisons, prioritizing newly failing, recovered, and still-failing steps. Matching uses step keys, job type, matrix values, and parallel index/total. When both jobs lack keys, it falls back to the exact nonblank name plus type, group key, matrix values, and parallel index/total, only when that combination is unique in each build. Matched pairs expose `match_method: "step_key"` or `"name_fallback"`; fallback matches carry a warning that they are heuristic. Unnamed unkeyed jobs and duplicate identities remain unmatched. Explicit keys never fall back to names, even when a key was added, removed, or changed between builds. Added/removed means a job identity is present in only one build, so renaming unkeyed jobs or changing matrix values or parallelism can also produce added/removed entries. Retried attempts are excluded; final-attempt states and retry counts remain visible.

Execution times and deltas cover final attempts only. Scheduling time is `scheduled_at` to `started_at`, not dependency or manual waiting. These are not build wall-clock comparisons or total retry costs. Missing or inconsistent timestamps omit the corresponding timing. Unfinished builds are explicitly identified as changing snapshots.

Any change in `soft_failed` is reported as `state_changed`: transitions between soft and hard failures, even when both jobs have state `failed`, and between passed and soft-failed jobs, which are never reported as `newly_failing` or `recovered` because a soft failure does not block the build. A passed baseline build can contain soft-failed jobs.

By default, up to three newly blocking failures include their last 20 log entries: `newly_failing` jobs first, then `state_changed` jobs that are now hard failures, such as a job that soft-failed in the baseline. Logs are bounded to 8 KiB of log content each. Set `include_logs: false` to omit logs. Log errors do not discard the comparison, except HTTP 401 authentication errors, which propagate through the server's reauthentication path. The tool requires `read_builds` and `read_build_logs` scopes. Use `get_build_failure_summary` or `tail_logs` to investigate further; a shared failing step does not establish a shared root cause or make a retry safe.

Baseline discovery searches at most 500 candidates. If none is found, the response says no comparison was performed and asks for an explicit baseline. Job inventories are limited to 1,000 jobs per build; larger inventories return an error instead of misleading partial added/removed results. Output omissions are reported separately from the complete outcome counts.

---

## Inspecting Test Scheduler pools

The read-only `tests` toolset includes three Test Scheduler tools:

- `list_test_pools`: find pools for a pipeline/build, with optional
  case-insensitive exact `key` filtering.
- `get_test_pool`: inspect a pool's state, planning errors, retry/lease policies,
  and optional planning details.
- `get_test_pool_metrics`: read timestamped workload, attempt/result counts,
  lease holds, and timing for one pool.

These reads require `read_test_pool` and access to the build and suite, not
`read_suites`. Scheduler must be enabled for the organization. The tools are
available in read-only mode, but excluded from minimum-access mode.

From a build URL, use `get_build` to obtain the build's `id` and `get_pipeline`
to obtain the pipeline's `id`. These discovery calls need `read_builds` and
`read_pipelines`, respectively. Pass those UUIDs as `build_uuid` and
`pipeline_uuid`, with `org_slug`, to `list_test_pools`; use a returned `id` as
`pool_uuid` for detail or metrics, retaining `build_uuid`. If discovery tools
are not enabled, supply the UUIDs directly, not build numbers or pipeline slugs.

Listing returns one page (default 30, maximum 100); no pages are fetched
automatically. Continue with `after` or `before` from the returned cursor links,
keeping the same pipeline, build, and key filters. Only accessible, unexpired,
matching pools are listed; an empty page does not prove no pools exist.

Metrics can lag recent writes and are unavailable after pool expiry. Scope
conclusions to the pool's Scheduler-managed attempts at `observed_at`, not
unique tests or the whole build. Neither `drained` nor zero active leases alone
proves completion or success; use outstanding work and result counts. One
snapshot cannot establish a stall or execution history. These tools do not
mutate pools, upload entries, or manage leases.

Local or self-hosted tool support does not establish hosted availability.
Hosted use also requires a deployment exposing these tools and OAuth access
with the required scopes.

---

## Inspecting Test Engine workflows

The read-only `list_test_workflows` and `get_test_workflow` tools in the `tests`
toolset expose a suite's configured monitors, filters, alarm/recovery actions,
and links. Both require `read_suites` and suite access. Supply `org_slug` and
`test_suite_slug` (a slug or UUID) to list workflows:

```json
{"org_slug": "acme", "test_suite_slug": "backend"}
```

To inspect one, call `get_test_workflow` with the same organization and suite
and an item's `id` as `workflow_id`.

Use the configured labels with `list_tests` to find marked tests; labels alone
do not rank flakiness. Workflows describe configuration, not proof an action
ran or event history. Both tools always replace webhook endpoints with
`[REDACTED]`, regardless of the caller's API permissions.

---

## Inspecting Test Engine span aggregates

The read-only `tests` toolset includes four span aggregate tools requiring
`read_suites`:

- `list_span_aggregate_scopes`: supply `org_slug`, `test_suite_slug`, and an
  optional `period` to list instrumentation scopes by total duration. OTel
  trace ingestion must be enabled. Aggregates have hourly precision and
  one-month retention; the requested period must fit the organization's API
  history allowance.
- `list_span_aggregate_scopes_for_build`: supply `org_slug` and `build_uuid`
  to list instrumentation scopes across the build's visible suites. Requires
  OTel trace ingestion and access to the build's pipeline.
- `list_span_aggregate_names`: supply `org_slug`, `test_suite_slug`, and
  `scope_name` to get span-name statistics for a suite. Supports the same
  `period` values and retention as `list_span_aggregate_scopes`, plus the
  `sort` and `limit` options described below. Requires OTel trace ingestion.
- `list_span_aggregate_names_for_build`: supply `org_slug`, `build_uuid` (not
  the pipeline build number), and `scope_name` to get span-name statistics
  across the build's visible suites. Use an empty string for the unnamed
  scope. Requires access to the build's pipeline. Optional `sort` defaults to
  `-total`, and `limit` defaults to 20 (maximum 100). Check
  `span_names_truncated` before treating the result as complete.

Durations are in nanoseconds. Totals sum span durations rather than measuring
wall-clock time; p50 and p95 values are approximate. No span aggregate tool is
paginated. Both span-name tools accept an empty `scope_name` for the unnamed
scope and return `span_names_truncated` when more names exist.

---

## Library Usage

The exported Go API of this module should be considered unstable, and subject to breaking changes as we evolve this project.

---

## Security

To ensure the MCP server is run in a secure environment, we recommend running it in a container.

This image is built from [cgr.dev/chainguard/static](https://images.chainguard.dev/directory/image/static/versions) and runs as an unprivileged user.

### Passing identity headers through HTTP mode

Self-hosted HTTP deployments can forward selected headers from each inbound MCP request to the Buildkite API:

```bash
BUILDKITE_API_TOKEN=bkua_xxx \
  buildkite-mcp-server http \
  --passthrough-http-header X-User-Identity
```

Repeat `--passthrough-http-header` to allow more than one header, or set a comma-separated `BUILDKITE_PASSTHROUGH_HTTP_HEADERS` value. Only explicitly allowed headers are forwarded, and only to the origin configured by `BUILDKITE_BASE_URL`. They are removed from requests redirected elsewhere.

To authenticate each MCP request with its own Buildkite API token, allow `Authorization` and omit the process-wide token:

```bash
BUILDKITE_PASSTHROUGH_HTTP_HEADERS=Authorization \
  buildkite-mcp-server http
```

In this mode every `/mcp` request must contain exactly one non-empty `Authorization` header. Missing credentials return HTTP 401; the server never falls back to a shared API token. The reverse proxy in front of the MCP server is responsible for authenticating callers and setting or validating any forwarded identity headers.

Header passthrough is not available in stdio mode. Before serving job logs, the server verifies that the current caller can access the job log. This check is performed for every log-tool request, including when the log data is already cached.

---

## Contributing

Development guidelines are in [`DEVELOPMENT.md`](DEVELOPMENT.md).

---

## License

MIT © Buildkite

SPDX-License-Identifier: MIT
