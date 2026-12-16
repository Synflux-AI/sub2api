import hashlib
import io
import os
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile
import textwrap
import unittest
from unittest.mock import patch
import zipfile

import linky_candidate as candidate


SHA = "a" * 40


def package(filename="./index.html", kind=tarfile.REGTYPE):
    archive = io.BytesIO()
    with tarfile.open(fileobj=archive, mode="w:gz") as bundle:
        entry = tarfile.TarInfo(filename)
        entry.type = kind
        entry.size = 4
        bundle.addfile(entry, io.BytesIO(b"demo"))
    return archive.getvalue()


class CandidateTest(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.archive = Path(directory.name) / candidate.ARCHIVE
        self.destination = Path(directory.name) / "dist"
        self.run = dict(id=12, run_number=4, run_attempt=2, event="push", head_sha=SHA,
                        path=candidate.WORKFLOW, head_branch="release", status="completed",
                        conclusion="success", head_repository={"full_name": candidate.REPO})
        self.runs = dict(total_count=1, workflow_runs=[self.run])
        stream = io.BytesIO()
        with zipfile.ZipFile(stream, "w") as bundle:
            bundle.writestr(candidate.ARCHIVE, package())
        self.payload = stream.getvalue()
        self.artifact = dict(id=15, expired=False, name=f"linky-frontend-{SHA}",
                             workflow_run=dict(id=12, head_sha=SHA, head_branch="release"),
                             digest="sha256:" + hashlib.sha256(self.payload).hexdigest())
        self.artifacts = dict(total_count=1, artifacts=[self.artifact])

    def metadata(self, path):
        if path == f"actions/runs?branch=release&event=push&head_sha={SHA}&per_page=100":
            return self.runs
        self.assertEqual(path, f"actions/runs/12/artifacts?name=linky-frontend-{SHA}")
        return self.artifacts

    def download(self, args, *, stdout=None, check, timeout):
        self.assertTrue(check)
        if stdout is not None:
            self.assertEqual(args, ["gh", "api", f"repos/{candidate.REPO}/actions/artifacts/15/zip"])
            stdout.write(self.payload)
            return
        self.assertEqual(args, [
            "gh", "attestation", "verify", str(self.archive), "--repo", candidate.REPO,
            "--cert-identity", "https://github.com/Synflux-AI/sub2api/.github/workflows/"
            "linky-candidate.yml@refs/heads/release", "--source-ref", "refs/heads/release",
            "--source-digest", SHA, "--deny-self-hosted-runners",
        ])

    def restore(self):
        with patch.object(candidate, "metadata", self.metadata):
            return candidate.restore(SHA, self.archive)

    def test_verified_retry(self):
        self.runs.update(total_count=2, workflow_runs=[dict(self.run, id=11, run_number=3), self.run])
        with patch.object(subprocess, "run", side_effect=self.download) as command:
            for _ in range(2):
                self.assertTrue(self.restore())
            self.assertEqual(command.call_count, 4)
        candidate.unpack(self.archive, self.destination)
        self.assertEqual((self.destination / "index.html").read_bytes(), b"demo")

    def test_misses_rebuild(self):
        with patch.object(subprocess, "run") as command:
            self.artifact["expired"] = True
            self.assertFalse(self.restore())
            self.artifacts.update(total_count=0, artifacts=[])
            self.assertFalse(self.restore())
            self.run["status"] = "in_progress"
            self.assertFalse(self.restore())
            self.runs.update(total_count=0, workflow_runs=[])
            self.assertFalse(self.restore())
            command.assert_not_called()

    def test_reject_run_or_artifact_mismatch(self):
        for record, fields in [
            (self.run, dict(head_sha="b" * 40, event="pull_request", head_branch="other",
                            head_repository={"full_name": "other/repo"}, conclusion="failure")),
            (self.run, dict(conclusion="cancelled")),
            (self.runs, dict(total_count=2)),
            (self.artifacts, dict(total_count=2)),
            (self.artifact, dict(name="wrong")),
            (self.artifact["workflow_run"], dict(id=13, head_branch="other", head_sha="b" * 40)),
        ]:
            for key, value in fields.items():
                with self.subTest(key=key), patch.dict(record, {key: value}), self.assertRaises(ValueError):
                    self.restore()

    def test_digest_mismatch_before_verification(self):
        self.payload += b"changed"
        with patch.object(subprocess, "run", side_effect=self.download) as command:
            with self.assertRaisesRegex(ValueError, "摘要"):
                self.restore()
            self.assertEqual(command.call_count, 1)
        self.assertFalse(self.archive.exists())

    def test_signature_failure_then_retry(self):
        def reject(args, **kwargs):
            self.download(args, **kwargs)
            if args[1] == "attestation":
                raise subprocess.CalledProcessError(1, args)

        with patch.object(subprocess, "run", side_effect=reject), self.assertRaises(subprocess.CalledProcessError):
            self.restore()
        self.assertFalse(self.destination.exists())
        with patch.object(subprocess, "run", side_effect=self.download):
            self.assertTrue(self.restore())

    def test_api_timeout(self):
        with patch.object(candidate, "metadata", side_effect=TimeoutError), self.assertRaises(TimeoutError):
            candidate.candidate(SHA)

    def test_unsafe_archive(self):
        for data in (package("../escaped"), package(kind=tarfile.SYMTYPE)):
            self.archive.write_bytes(data)
            with self.assertRaises((tarfile.FilterError, ValueError)):
                candidate.unpack(self.archive, self.destination)
        self.assertFalse((self.destination.parent / "escaped").exists())


class FallbackTest(unittest.TestCase):
    """在临时仓库运行实际选择脚本，用假校验器模拟解包中途失败。"""

    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.workspace = self.root / "source"
        self.web = self.workspace / "backend/internal/web"
        self.web.mkdir(parents=True)
        (self.web / "embed.go").write_text("package web")
        self.dist = self.web / "dist"
        self.output = self.root / "output"
        self.script = Path(__file__).resolve().with_name("linky_candidate.sh")
        self.workflow = (self.script.parents[2] / ".github/workflows/linky-release.yml").read_text()
        self.git("init", "-q")
        self.git("add", ".")
        self.git("-c", "user.name=Test", "-c", "user.email=test@example.com",
                 "commit", "--no-gpg-sign", "-qm", "测试源码")
        self.sha = self.git("rev-parse", "HEAD")
        (self.root / "linky_candidate.py").write_text('''
import os
from pathlib import Path
Path("dist").mkdir()
Path("dist/index.html").write_text("candidate")
Path(os.environ["RUNNER_TEMP"], "called").touch()
raise SystemExit(int(os.environ["RESULT"]))
''')

    def git(self, *args):
        return subprocess.check_output(["git", *args], cwd=self.workspace, text=True).strip()

    def select(self, status, attempt=1, sha=None):
        self.output.write_text("")
        env = dict(os.environ, GITHUB_RUN_ATTEMPT=str(attempt), TARGET_SHA=sha or self.sha,
                   RUNNER_TEMP=str(self.root), GITHUB_OUTPUT=str(self.output), RESULT=str(status))
        result = subprocess.run(["bash", str(self.script)], cwd=self.workspace, env=env,
                                text=True, capture_output=True)
        self.assertEqual(list(self.root.glob("linky-candidate.*")), [])
        return result

    def test_verified_only(self):
        result = self.select(0)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.output.read_text(), "hit=true\n")
        self.assertEqual((self.dist / "index.html").read_text(), "candidate")

    def test_image_workflow_hands_off_only_verified_dist(self):
        # 执行镜像工作流中的真实 shell，模拟校验器在当前目录写出 dist。
        workflow = (self.script.parents[2] / ".github/workflows/linky-image.yml").read_text()
        step = workflow.split("- name: Reuse signed frontend", 1)[1].split("run: |", 1)[1]
        command = textwrap.dedent(step.split("      - run:", 1)[0])
        tools = self.workspace / "tools/ci"
        tools.mkdir(parents=True)
        (tools / "linky_candidate.py").write_bytes((self.root / "linky_candidate.py").read_bytes())
        env = dict(os.environ, RUNNER_TEMP=str(self.root), GITHUB_WORKSPACE=str(self.workspace))
        for status in (1, 0):
            result = subprocess.run(["bash", "-e", "-c", command], cwd=self.workspace,
                                    env=dict(env, RESULT=str(status)), capture_output=True, text=True)
            self.assertEqual(result.returncode, status, result.stderr)
            self.assertFalse((self.workspace / "dist").exists())
            self.assertEqual(self.dist.exists(), status == 0)
        self.assertEqual((self.dist / "index.html").read_text(), "candidate")

    def test_failure_timeout_and_miss_leave_clean_source(self):
        for status in (1, 124, 3):
            with self.subTest(status=status):
                result = self.select(status)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn("::warning::", result.stdout)
                self.assertIn(self.sha, result.stdout)
                self.assertEqual(self.output.read_text(), "hit=false\n")
                self.assertFalse(self.dist.exists())
                self.assertEqual(self.git("status", "--porcelain"), "")

    def test_retry_never_contacts_candidate(self):
        for attempt in (2, 3):
            result = self.select(1, attempt)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("跳过候选", result.stdout)
            self.assertEqual(self.output.read_text(), "hit=false\n")
            self.assertFalse((self.root / "called").exists())

    def test_cancel_is_fatal(self):
        for status in (130, 137, 143):
            self.assertEqual(self.select(status).returncode, status)
            self.assertEqual(self.output.read_text(), "")
            self.assertFalse(self.dist.exists())

    def test_wrong_or_dirty_checkout_is_fatal(self):
        self.assertNotEqual(self.select(1, sha=SHA).returncode, 0)
        (self.web / "embed.go").write_text("changed")
        self.assertNotEqual(self.select(1, attempt=2).returncode, 0)
        self.assertEqual(self.output.read_text(), "")

    def test_source_failure_stops_before_upload(self):
        job = self.workflow.split("  build-frontend:\n", 1)[1].split("  release:\n", 1)[0]
        self.assertNotIn("continue-on-error", job)
        self.assertNotIn("always()", job)
        self.assertIn("ref: ${{ needs.gate.outputs.sha }}", job)
        self.assertIn("needs: [gate, update-version, build-frontend]", self.workflow)
        commands = re.findall(r"^        run: (pnpm .*)$", job, re.MULTILINE)
        self.assertEqual(commands, ["pnpm install --frozen-lockfile", "pnpm run build"])
        self.assertEqual(job.count("if: steps.candidate.outputs.hit != 'true'"), 4)
        for attempt in (1, 2):
            self.assertEqual(self.select(1, attempt).returncode, 0)
            self.assertEqual(self.output.read_text(), "hit=false\n")
            for failed in commands:
                script = 'pnpm() { if [[ "pnpm $*" == "$FAILED" ]]; then return 42; fi; }\n'
                result = subprocess.run(["bash", "-ec", script + "\n".join(commands)],
                                        cwd=self.workspace, env=dict(os.environ, FAILED=failed))
                self.assertEqual(result.returncode, 42)
                self.assertFalse(self.dist.exists())


if __name__ == "__main__":
    unittest.main()
