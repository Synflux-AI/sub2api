import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import linky_gate as gate
import linky_metrics as metrics


SHA = "a" * 40
TAG = "v1.2.3.4"
TARGET = (SHA, "b" * 40)
CI = "linky-ci.yml"


def run_record(workflow=CI, **changes):
    run = dict(id=11, run_number=2, run_attempt=1, status="completed", conclusion="success",
               head_sha=SHA, event="push", head_branch="release", head_repository={"full_name": "org/repo"},
               path=f".github/workflows/{workflow}")
    return {**run, **changes}


def jobs_for(workflow):
    return [dict(name=name, run_id=11, head_sha=SHA, run_attempt=1,
                 status="completed", conclusion="success") for name in gate.REQUIRED[workflow]]


@patch.dict(os.environ, GITHUB_REPOSITORY="org/repo", GITHUB_EVENT_NAME="push",
            GITHUB_REF=f"refs/tags/{TAG}", GITHUB_SHA=SHA)
class GateTest(unittest.TestCase):
    def test_parallel_go_suites(self):
        workflow = Path(__file__).resolve().parents[2] / ".github/workflows/linky-ci.yml"
        job = workflow.read_text().split("\n  test:\n", 1)[1].split("\n  frontend:", 1)[0]
        self.assertIn("needs: [unit, integration]", job)
        self.assertIn("if: always()", job)
        script = job.split("run: |\n", 1)[1]
        env = dict(UNIT_JOB="success", UNIT_TESTS="success",
                   INTEGRATION_JOB="success", INTEGRATION_TESTS="success")
        subprocess.run(["bash", "-e", "-c", script], env=env, check=True)
        for field in env:
            for result in ("failure", "cancelled", "skipped", ""):
                with self.subTest(field=field, result=result):
                    process = subprocess.run(["bash", "-e", "-c", script],
                                             env={**env, field: result}, stdout=subprocess.PIPE)
                    self.assertNotEqual(process.returncode, 0)

    @patch.object(gate, "git")
    def test_tag_resolution(self, git):
        for event in ("push", "workflow_dispatch"):
            os.environ["GITHUB_EVENT_NAME"] = event
            git.side_effect = ["", SHA, "", TARGET[1]]
            self.assertEqual(gate.resolve(TAG), TARGET)
            git.assert_any_call("rev-parse", f"refs/tags/{TAG}^{{commit}}")
            git.assert_any_call("merge-base", "--is-ancestor", SHA, "refs/remotes/origin/release")
        for invalid in ("release", "v1.2", "v1.2.3;exit", "v1.2.3\n"):
            with self.assertRaises(ValueError):
                gate.resolve(invalid)

    @patch.object(gate, "git")
    def test_wrong_commit_or_ancestry(self, git):
        git.side_effect = ["", "c" * 40, ""]
        with self.assertRaises(ValueError):
            gate.resolve(TAG)
        git.side_effect = ["", SHA, subprocess.CalledProcessError(1, "git")]
        with self.assertRaises(subprocess.CalledProcessError):
            gate.resolve(TAG)

    @patch.object(gate, "api")
    def test_latest_trusted_run_only(self, api):
        for change in (dict(event="pull_request"), dict(head_branch="main"), dict(head_sha="other"),
                       dict(head_repository={"full_name": "fork/repo"}), dict(path="other.yml")):
            api.return_value = dict(total_count=1, workflow_runs=[run_record(**change)])
            with self.assertRaises(ValueError):
                gate.latest(CI, SHA)
        api.return_value = dict(total_count=0, workflow_runs=[])
        with self.assertRaises(ValueError):
            gate.latest(CI, SHA)
        for conclusion in ("failure", "cancelled", "skipped", "timed_out", "neutral"):
            runs = [run_record(run_number=1, run_attempt=9), run_record(conclusion=conclusion)]
            api.return_value = dict(total_count=2, workflow_runs=runs)
            with self.assertRaises(ValueError):
                gate.passed(CI, gate.latest(CI, SHA))

    @patch.object(gate, "api")
    def test_required_jobs_and_partial_retry(self, api):
        for workflow in gate.REQUIRED:
            run = run_record(workflow, run_attempt=2)
            jobs = jobs_for(workflow)
            api.return_value = dict(total_count=len(jobs), jobs=jobs)
            with self.assertRaises(ValueError):
                gate.passed(workflow, run)
            jobs[0]["run_attempt"] = 2
            self.assertTrue(gate.passed(workflow, run))
            for change in (dict(conclusion="skipped"), dict(conclusion="failure"),
                           dict(conclusion="cancelled"), dict(status="queued"), dict(run_id=10),
                           dict(name="unrelated"), dict(head_sha="other"), dict(name=jobs[0]["name"])):
                with patch.dict(jobs[1], change), self.assertRaises(ValueError):
                    gate.passed(workflow, run)

    @patch.object(gate.time, "sleep")
    @patch.object(gate, "resolve", return_value=TARGET)
    @patch.object(gate, "api")
    def test_wait_then_success_and_drift(self, api, resolve, sleep):
        responses = []
        for workflow in gate.REQUIRED:
            jobs = jobs_for(workflow)
            responses.extend([dict(total_count=1, workflow_runs=[run_record(workflow)]),
                              dict(total_count=len(jobs), jobs=jobs)])
        queued = dict(total_count=1, workflow_runs=[run_record(status="queued", conclusion=None)])
        api.side_effect = [queued, *responses[2:], *responses]
        gate.verify(TAG, TARGET)
        sleep.assert_called_once_with(30)
        resolve.return_value = (SHA, "changed")
        api.side_effect = responses
        with self.assertRaises(ValueError):
            gate.verify(TAG, TARGET)

    @patch.object(gate, "api", side_effect=TimeoutError("API"))
    def test_timeout_and_api_failure(self, api):
        with self.assertRaisesRegex(TimeoutError, "API"):
            gate.verify(TAG, TARGET)
        with patch.object(gate.time, "monotonic", side_effect=[0, 1501]):
            with self.assertRaisesRegex(TimeoutError, "主线检查超时"):
                gate.verify(TAG, TARGET)


class MetricsTest(unittest.TestCase):
    def test_pipeline_exit_status(self):
        workflow = Path(__file__).resolve().parents[2] / ".github/workflows/linky-ci.yml"
        lines = workflow.read_text().splitlines()
        pipelines = ["\n".join(lines[i:i + 2]) for i, line in enumerate(lines)
                     if '| tee "$RUNNER_TEMP/linky-' in line]
        self.assertEqual(len(pipelines), 2)
        with tempfile.TemporaryDirectory() as tmp:
            for pipeline in pipelines:
                for code in (0, 17):
                    stub = 'make() { return "$CODE"; }\ngo() { return "$CODE"; }\n'
                    result = subprocess.run(["bash", "-e", "-c", stub + pipeline],
                                            env=dict(os.environ, RUNNER_TEMP=tmp, CODE=str(code)))
                    self.assertEqual(result.returncode, code)

    def test_packages(self):
        lines = ["ok  example/a  0.021s", "FAIL\texample/b\t1.200s", "ok  example/c  (cached)",
                 "?  example/d  [no test files]", "FAIL example/e [build failed]", "FAIL"]
        self.assertEqual(list(metrics.package_rows(lines)), [
            "| example/a | ok | 0.021s |", "| example/b | FAIL | 1.200s |",
            "| example/c | ok | (cached) |", "| example/d | ? | [no test files] |",
            "| example/e | FAIL | [build failed] |",
        ])

    def test_queue_and_cache(self):
        job = dict(created_at="2026-01-01T23:59:58Z", started_at="2026-01-02T00:00:03Z")
        self.assertEqual(metrics.queue_seconds(job), 5)
        self.assertEqual([metrics.cache_status(hit, "success") for hit in ("true", "false", "")],
                         ["精确命中", "前缀命中", "未命中"])
        self.assertEqual(metrics.cache_status("", "failure"), "failure")


if __name__ == "__main__":
    unittest.main()
