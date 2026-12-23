"""Run with python3 -B -m unittest discover -s evals/scripts -p 'test_resolve_fixture_job.py'.

Requires bash, jq and yq. A stub curl stands in for the Buildkite API, so no
network access is used.
"""

from datetime import datetime, timedelta, timezone
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


SCRIPTS = Path(__file__).parent
BUILD_URL = "https://buildkite.com/anothertest/program-status-eval-fixtures/builds/{}"

# Serves the next queued response file (responses/1.json, 2.json, ...; the
# last one repeats) and logs each requested URL, like `curl -fsS` would.
STUB_CURL = """#!/bin/bash
set -eu
url="${@: -1}"
echo "$url" >> "$STUB_DIR/requests"
n=$(wc -l < "$STUB_DIR/requests" | tr -d " ")
file="$STUB_DIR/responses/$n.json"
[[ -f "$file" ]] || file="$(ls "$STUB_DIR"/responses/*.json | sort -V | tail -n1)"
[[ "$(cat "$file")" != FAIL ]] || exit 22
cat "$file"
"""

# Keeps build meta-data as files in $STUB_DIR/meta and logs each call. Like the
# real agent, `exists` exits 100 for a missing key.
STUB_AGENT = """#!/bin/bash
set -eu
echo "$*" >> "$STUB_DIR/agent-calls"
[[ "$1 $2" == "meta-data "* ]] || exit 2
file="$STUB_DIR/meta/$(printf '%s' "$3" | tr -c 'A-Za-z0-9' _)"
case "$2" in
    exists) [[ -f "$file" ]] || exit 100 ;;
    get) cat "$file" ;;
    set) mkdir -p "$STUB_DIR/meta"; if [[ $# -ge 4 ]]; then printf '%s' "$4"; else cat; fi > "$file" ;;
    *) exit 2 ;;
esac
"""


def build(number, jobs, age_days=1):
    finished = datetime.now(timezone.utc) - timedelta(days=age_days)
    return {
        "number": number,
        "state": "failed",
        "web_url": BUILD_URL.format(number),
        # The API reports milliseconds.
        "finished_at": finished.strftime("%Y-%m-%dT%H:%M:%S.123Z"),
        "jobs": [{"id": f"job-{number}-{key}", "step_key": key, "state": state, "retried": False}
                 for key, state in jobs],
    }


FIXTURE_JOBS = [
    ("buried_test_failure", "failed"),
    ("recovered_then_fatal", "failed"),
    ("multi_error_lint_and_typecheck", "failed"),
    ("timed_out_blocked", "timed_out"),
    ("no_markers_control", "failed"),
    ("passing_smoke_check", "passed"),
]


class StubApi:
    def __init__(self, root):
        self.dir = root / "stub"
        (self.dir / "responses").mkdir(parents=True)
        self.bin = root / "bin"
        self.bin.mkdir()
        curl = self.bin / "curl"
        curl.write_text(STUB_CURL)
        curl.chmod(0o755)

    def respond(self, *bodies):
        for i, body in enumerate(bodies, 1):
            text = body if isinstance(body, str) else json.dumps(body)
            (self.dir / "responses" / f"{i}.json").write_text(text)

    def requests(self):
        path = self.dir / "requests"
        return path.read_text().splitlines() if path.exists() else []


class ResolveBase(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.api = StubApi(self.root)
        tmpdir = self.root / "tmp"
        tmpdir.mkdir()
        # Local mode by default: no inherited CI job id or API token.
        self.env = {k: v for k, v in os.environ.items()
                    if k not in ("BUILDKITE_API_TOKEN", "BUILDKITE_JOB_ID")}
        self.env.update(PATH=f"{self.api.bin}{os.pathsep}{os.environ['PATH']}",
                        STUB_DIR=str(self.api.dir), TMPDIR=str(tmpdir),
                        BUILDKITE_API_TOKEN="test-token", ORG_SLUG="anothertest",
                        DATETIME="2026-12-08-010203")

    def resolve(self, step_key, **env):
        vars_file = self.root / f"vars-{len(list(self.root.glob('vars-*')))}"
        vars_file.write_text("")
        result = subprocess.run(
            [str(SCRIPTS / "resolve-fixture-job.sh"), step_key],
            env={**self.env, "SCENARIO_VARS_FILE": str(vars_file), **env},
            capture_output=True, text=True, timeout=15)
        return result, vars_file.read_text()


class ResolveFixtureJobTest(ResolveBase):
    def test_selects_failed_or_timed_out_job_by_step_key(self):
        self.api.respond([build(4, FIXTURE_JOBS)])
        for key in ("buried_test_failure", "timed_out_blocked", "no_markers_control"):
            with self.subTest(key=key):
                result, written = self.resolve(key)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(written, f"JOB_URL={BUILD_URL.format(4)}#job-4-{key}\n")
        self.assertEqual(self.api.requests(), [
            "https://api.buildkite.com/v2/organizations/anothertest/pipelines/"
            "program-status-eval-fixtures/builds?branch=main&state=failed&per_page=1"])

    def test_ignores_retried_job(self):
        retried = build(4, FIXTURE_JOBS)
        retried["jobs"][0].update(retried=True)
        retried["jobs"].append({"id": "job-4-retry", "step_key": "buried_test_failure",
                                "state": "failed", "retried": False})
        self.api.respond([retried])
        result, written = self.resolve("buried_test_failure")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(written, f"JOB_URL={BUILD_URL.format(4)}#job-4-retry\n")

    def test_build_is_pinned_for_the_run(self):
        # A newer build finishes between the two arms of a pair.
        self.api.respond([build(4, FIXTURE_JOBS)], [build(5, FIXTURE_JOBS)])
        first, a = self.resolve("buried_test_failure")
        second, b = self.resolve("buried_test_failure")
        self.assertEqual((first.returncode, second.returncode), (0, 0), first.stderr + second.stderr)
        self.assertEqual(a, b)
        self.assertIn("/builds/4#", a)
        self.assertEqual(len(self.api.requests()), 1)
        # The next run (a new DATETIME) picks up the newer build.
        later, c = self.resolve("buried_test_failure", DATETIME="2026-12-15-010203")
        self.assertEqual(later.returncode, 0, later.stderr)
        self.assertIn("/builds/5#", c)

    def test_fails_loudly(self):
        cases = {
            "token": ({"BUILDKITE_API_TOKEN": ""}, [build(4, FIXTURE_JOBS)], "buried_test_failure",
                      "BUILDKITE_API_TOKEN is unset"),
            "request": ({}, "FAIL", "buried_test_failure", "request failed"),
            "no build": ({}, [], "buried_test_failure", "no failed build finished in the last 30 days"),
            "expired build": ({}, [build(4, FIXTURE_JOBS, age_days=31)], "buried_test_failure",
                              "no failed build finished in the last 30 days"),
            "passed job": ({}, [build(4, FIXTURE_JOBS)], "passing_smoke_check", "no single failed"),
            "unknown step": ({}, [build(4, FIXTURE_JOBS)], "missing_step", "no single failed"),
        }
        for name, (env, body, key, message) in cases.items():
            with self.subTest(name):
                self.api.respond(body)
                shutil.rmtree(self.env["TMPDIR"])
                os.mkdir(self.env["TMPDIR"])
                result, written = self.resolve(key, **env)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(message, result.stderr)
                self.assertEqual(written, "")
                # A failed build lookup never pins a build for later entries.
                if key != "buried_test_failure":
                    continue
                self.assertEqual(os.listdir(self.env["TMPDIR"]), [])


class ResolveFixtureJobCiTest(ResolveBase):
    """CI mode: the pin lives in build meta-data, shared across containers."""

    def setUp(self):
        super().setUp()
        agent = self.api.bin / "buildkite-agent"
        agent.write_text(STUB_AGENT)
        agent.chmod(0o755)
        self.env["BUILDKITE_JOB_ID"] = "job-uuid"

    def container(self, n):
        """Env of another parallel job: own TMPDIR and a slightly later DATETIME."""
        tmpdir = self.root / f"tmp-{n}"
        tmpdir.mkdir(exist_ok=True)
        return {"TMPDIR": str(tmpdir), "DATETIME": f"2026-12-08-01020{n}"}

    def agent_calls(self):
        path = self.api.dir / "agent-calls"
        return path.read_text().splitlines() if path.exists() else []

    def pin_only(self, **env):
        """The agent step's first job, from .buildkite/hooks/post-checkout."""
        return subprocess.run(
            [str(SCRIPTS / "resolve-fixture-job.sh"), "--pin-only"],
            env={k: v for k, v in {**self.env, **env}.items() if k not in ("DATETIME",)},
            capture_output=True, text=True, timeout=15)

    def sets(self):
        return [c for c in self.agent_calls() if c.startswith("meta-data set ")]

    def test_pin_only_sets_trimmed_meta_data(self):
        noisy = build(4, FIXTURE_JOBS)
        noisy["creator"] = {"name": "someone"}
        noisy["jobs"][0]["log_url"] = "https://example.invalid/log"
        self.api.respond([noisy])
        result = self.pin_only()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(len(self.api.requests()), 1)
        self.assertEqual(len(self.sets()), 1)
        key = "eval-fixture-pin:program-status-eval-fixtures:anothertest"
        self.assertTrue(self.sets()[0].startswith(f"meta-data set {key} "))
        pin = json.loads(next((self.api.dir / "meta").iterdir()).read_text())
        self.assertEqual(set(pin), {"number", "web_url", "finished_at", "jobs"})
        self.assertEqual(len(pin["jobs"]), len(FIXTURE_JOBS))
        for job in pin["jobs"]:
            self.assertEqual(set(job), {"id", "step_key", "state", "retried"})

    def test_entry_jobs_share_the_pin_and_a_retried_first_job_keeps_it(self):
        # A newer build finishes after the first job pinned build 4.
        self.api.respond([build(4, FIXTURE_JOBS)], [build(5, FIXTURE_JOBS)])
        first = self.pin_only()
        self.assertEqual(first.returncode, 0, first.stderr)
        retried = self.pin_only()
        self.assertEqual(retried.returncode, 0, retried.stderr)
        self.assertIn("keeping pinned build 4", retried.stderr)
        for n, key in ((1, "buried_test_failure"), (2, "buried_test_failure"), (3, "timed_out_blocked")):
            with self.subTest(container=n):
                result, written = self.resolve(key, **self.container(n))
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(written, f"JOB_URL={BUILD_URL.format(4)}#job-4-{key}\n")
        self.assertEqual(len(self.api.requests()), 1)
        self.assertEqual(len(self.sets()), 1)

    def test_entry_job_without_pin_fails(self):
        # Entry jobs never resolve or set the pin themselves: only the first
        # job writes it, so there is no race between writers.
        self.api.respond([build(4, FIXTURE_JOBS)])
        result, written = self.resolve("buried_test_failure")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("no fixture pin", result.stderr)
        self.assertEqual(written, "")
        self.assertEqual(self.api.requests(), [])
        self.assertEqual(self.sets(), [])

    def test_corrupt_meta_data_fails_loudly(self):
        for name, value in (("not json", "oops{"), ("no web_url", '{"number": 4}')):
            with self.subTest(name):
                self.api.respond([build(5, FIXTURE_JOBS)])
                meta = self.api.dir / "meta"
                meta.mkdir(exist_ok=True)
                (meta / "eval_fixture_pin_program_status_eval_fixtures_anothertest").write_text(value)
                result, written = self.resolve("buried_test_failure")
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("not a valid pin", result.stderr)
                self.assertEqual(written, "")
                self.assertEqual(self.api.requests(), [])

    def test_meta_data_check_error_fails_without_setting_pin(self):
        # An agent API error from `exists` is not "no pin".
        self.api.respond([build(5, FIXTURE_JOBS)])
        agent = self.api.bin / "buildkite-agent"
        agent.write_text(STUB_AGENT.replace('exists) [[ -f "$file" ]] || exit 100 ;;', 'exists) exit 1 ;;'))
        for name, run in (("pin-only", lambda: (self.pin_only(), "")),
                          ("entry", lambda: self.resolve("buried_test_failure"))):
            with self.subTest(name):
                result, written = run()
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("cannot check build meta-data", result.stderr)
                self.assertEqual(written, "")
        self.assertEqual(self.api.requests(), [])
        self.assertEqual(self.sets(), [])

    def test_meta_data_set_failure_fails_loudly(self):
        self.api.respond([build(4, FIXTURE_JOBS)])
        agent = self.api.bin / "buildkite-agent"
        agent.write_text(STUB_AGENT.replace('set) mkdir', 'set) exit 1; mkdir'))
        result = self.pin_only()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("cannot set build meta-data", result.stderr)

    def test_pin_only_needs_ci(self):
        result = self.pin_only(BUILDKITE_JOB_ID="")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("--pin-only needs CI", result.stderr)
        self.assertEqual(self.api.requests(), [])


class BabystandFixtureEntriesTest(unittest.TestCase):
    """Runs the real evals.yaml through babystand.sh up to the agent call."""

    def test_both_arms_render_the_same_pinned_job_url(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            api = StubApi(root)
            api.respond([build(4, FIXTURE_JOBS)], [build(5, FIXTURE_JOBS)])
            scripts = root / "scripts"
            scripts.mkdir()
            for name in ("babystand.sh", "resolve-fixture-job.sh"):
                shutil.copy2(SCRIPTS / name, scripts)
            shutil.copytree(SCRIPTS.parent / "prompts", root / "prompts")
            shutil.copy(SCRIPTS.parent / "evals.yaml", root)
            # The agent stub records each rendered prompt and stops the entry.
            (scripts / "claude.sh").write_text(
                '#!/bin/bash\ncp "$1" "$STUB_DIR/prompt-$ANNOTATION_CONTEXT_PREFIX.md"\nexit 1\n')
            for name, body in (
                ("gh", '[[ "$*" == "auth setup-git" ]]'),
                ("git", '[[ "$1" == "clone" ]] && mkdir -p "$3" || exit 1'),
                ("buildkite-mcp-server", "exit 0"),
            ):
                path = api.bin / name
                path.write_text("#!/bin/bash\n" + body + "\n")
                path.chmod(0o755)
            (scripts / "claude.sh").chmod(0o755)
            tmpdir = root / "tmp"
            tmpdir.mkdir()
            env = {k: v for k, v in os.environ.items()
                   if not k.startswith("MCP_EVAL_FRAMEWORK_")
                   and k not in ("DD_API_KEY", "BUILDKITE_JOB_ID")}
            env.update(HOME=tmp, TMPDIR=str(tmpdir), STUB_DIR=str(api.dir),
                       PATH=f"{api.bin}{os.pathsep}{os.environ['PATH']}",
                       BUILDKITE_API_TOKEN="test-token", RUN_IN_CI="true", LOCAL_CI="false",
                       DEBUG_PERMISSIONS="false", LOCAL_BYPASS_PERMISSION="false")
            result = subprocess.run(["bash", str(scripts / "babystand.sh")], env=env,
                                    capture_output=True, text=True, timeout=60)
            output = result.stdout + result.stderr
            self.assertNotIn("scenario setup failed", output)
            self.assertNotIn("unresolved placeholder", output)
            prompts = sorted(api.dir.glob("prompt-*.md"))
            # At least the enabled pair; any other enabled fixture entry must
            # resolve against the same pinned build too.
            self.assertGreaterEqual(len(prompts), 2, output)
            for prompt in prompts:
                text = prompt.read_text()
                self.assertRegex(text, rf"job at {BUILD_URL.format(4)}#job-4-\w+ failed")
                self.assertNotIn("{{.", text)
            self.assertEqual(len(api.requests()), 1)
            arms = [p.read_text() for p in prompts
                    if p.name in ("prompt-eval-diagnose-job.md", "prompt-eval-diagnose-job-program-status.md")]
            self.assertEqual(len(arms), 2)
            self.assertEqual(arms[0], arms[1])
            self.assertIn(f"{BUILD_URL.format(4)}#job-4-buried_test_failure", arms[0])


if __name__ == "__main__":
    unittest.main()
