import hashlib
import io
from pathlib import Path
import subprocess
import tarfile
import tempfile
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


if __name__ == "__main__":
    unittest.main()
