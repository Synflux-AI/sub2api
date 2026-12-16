import hashlib
import io
import json
import os
from pathlib import Path
import subprocess
import tarfile
import tempfile
import unittest
from unittest.mock import patch

import linky_image as image
import linky_predict as predict


SHA = "a" * 40
VERSION = "1.2.3.4"
DIGEST = "sha256:" + "b" * 64
OTHER = "sha256:" + "c" * 64
ROOT = Path(__file__).resolve().parents[2]


class PredictionTest(unittest.TestCase):
    def setUp(self):
        self.base = "0.2.29"
        tag = "v" + self.base
        obj, commit = predict.BASES[self.base]
        self.official = {tag: obj, tag + "^{}": commit}
        self.local = {tag + ".9": "9" * 40, tag + ".10": "1" * 40, tag + ".10^{}": "2" * 40}

    def test_prediction_only_from_confirmed_history(self):
        with patch.object(predict, "refs", side_effect=[self.official, self.local]), \
                patch.object(predict, "ancestor") as ancestor:
            self.assertEqual(predict.predict(self.base, SHA), "0.2.29.11")
            ancestor.assert_any_call(self.official["v0.2.29^{}"], SHA)
            ancestor.assert_any_call("2" * 40, SHA)

    def test_conflicts_or_unknown_base(self):
        for official, local in [({}, self.local), (self.official, {}),
                                (self.official, {**self.local, "v0.2.29": SHA}),
                                (self.official, {**self.local, "v0.2.30": SHA})]:
            with patch.object(predict, "refs", side_effect=[official, local]), \
                    patch.object(predict, "ancestor"), self.assertRaises(ValueError):
                predict.predict(self.base, SHA)
        with self.assertRaises(ValueError):
            predict.predict("9.8.7", SHA)

    def test_unreachable_or_wrong_ancestry(self):
        with patch.object(predict, "refs", side_effect=TimeoutError), self.assertRaises(TimeoutError):
            predict.predict(self.base, SHA)
        with patch.object(predict, "refs", return_value=self.official), \
                patch.object(predict, "ancestor", side_effect=ValueError), self.assertRaises(ValueError):
            predict.predict(self.base, SHA)


class ImageTest(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.archive = self.root / "image.tar"
        self.layout = self.root / "oci"
        self.layout.mkdir()
        env = patch.dict(os.environ, TARGET_SHA=SHA, VERSION=VERSION, RUNNER_TEMP=directory.name,
                         GITHUB_REPOSITORY=image.REPO, GITHUB_OUTPUT=str(self.root / "output"),
                         GITHUB_STEP_SUMMARY=str(self.root / "summary"), EXPECTED_DIGEST=OTHER)
        env.start()
        self.addCleanup(env.stop)

    def write_image(self, arch="amd64", corrupt=False, count=1):
        files = {}

        def blob(data):
            value = hashlib.sha256(data).hexdigest()
            files["blobs/sha256/" + value] = data
            return {"size": len(data), "digest": "sha256:" + value}

        config = blob(json.dumps({"architecture": arch, "os": "linux", "config": {"Labels": {
            "org.opencontainers.image.version": VERSION,
            "org.opencontainers.image.revision": SHA,
            "org.opencontainers.image.source": "https://github.com/" + image.REPO,
        }}}).encode())
        layer = blob(b"data")
        entry = blob(json.dumps({"mediaType": image.MANIFEST, "config": config, "layers": [layer]}).encode())
        entry["mediaType"] = image.MANIFEST
        files["index.json"] = json.dumps({"manifests": [entry] * count}).encode()
        if corrupt:
            files["blobs/sha256/" + layer["digest"][7:]] = b"evil"
        with tarfile.open(self.archive, "w") as bundle:
            for name, data in files.items():
                member = tarfile.TarInfo(name)
                member.size = len(data)
                bundle.addfile(member, io.BytesIO(data))
        return entry["digest"], config["digest"]

    def test_validate_manifest_and_config(self):
        expected = self.write_image()
        self.assertEqual(image.validate(self.archive, self.layout, SHA, VERSION), expected)

    def test_version_mismatch(self):
        self.write_image()
        with self.assertRaises(ValueError):
            image.validate(self.archive, self.layout, SHA, "1.2.3.5")

    def test_revision_mismatch(self):
        self.write_image()
        with self.assertRaises(ValueError):
            image.validate(self.archive, self.layout, "0" * 40, VERSION)

    def test_damaged_layer_wrong_platform_or_extra_manifest(self):
        for i, options in enumerate([dict(arch="arm64"), dict(corrupt=True), dict(count=2)]):
            self.write_image(**options)
            with self.subTest(options=options), self.assertRaises(ValueError):
                image.validate(self.archive, self.layout / str(i), SHA, VERSION)

    @patch.object(image, "check_binary")
    @patch.object(image, "restore")
    def test_isolate_rejected_candidate(self, restore, binary):
        def reject(sha, path, workflow, prefix):
            self.assertEqual((sha, workflow, prefix), (SHA, ".github/workflows/linky-image.yml", "linky-image"))
            path.write_bytes(b"unverified")
            raise subprocess.CalledProcessError(1, "gh")

        restore.side_effect = reject
        with self.assertRaises(subprocess.CalledProcessError):
            image.main("restore")
        binary.assert_not_called()
        self.assertEqual(list(self.root.iterdir()), [self.layout])

    @patch.object(image, "check_binary")
    def test_signed_hit(self, binary):
        expected = self.write_image()
        data = self.archive.read_bytes()
        self.archive.unlink()
        with patch.object(image, "restore", side_effect=lambda sha, path, *args: path.write_bytes(data)):
            image.main("restore")
        self.assertEqual(self.archive.read_bytes(), data)
        self.assertEqual((self.root / "output").read_text(), f"digest={expected[0]}\n")
        self.assertEqual(binary.call_args.args[1:], (*expected, SHA, VERSION))

    @patch.object(subprocess, "run")
    @patch.object(subprocess, "check_output")
    def test_binary_identity(self, command, run):
        line = f"INFO\tstdlog\tSub2API {VERSION} (commit: {SHA}, built: test)\t{{}}\n"
        for identity in [DIGEST, OTHER]:
            command.side_effect = [identity, line]
            image.check_binary(self.layout, DIGEST, OTHER, SHA, VERSION)
            self.assertIn(identity, command.call_args.args[0])
        for wrong in [line.replace(SHA, SHA[:8]), line.replace(VERSION, "1.2.3.40")]:
            command.side_effect = [DIGEST, wrong]
            with self.assertRaises(ValueError):
                image.check_binary(self.layout, DIGEST, OTHER, SHA, VERSION)

    @patch.object(image, "promote")
    def test_cross_job_digest_change(self, promote):
        self.write_image()
        with self.assertRaises(ValueError):
            image.main("publish")
        promote.assert_not_called()

    @patch.object(subprocess, "run")
    def test_only_exact_manifest_404_allows_creation(self, run):
        target = image.IMAGE + ":" + VERSION
        for error in ["unauthorized", "timed out", "unexpected 404", "token not found [http 404]:"]:
            run.return_value = subprocess.CompletedProcess([], 1, stderr=error)
            with self.assertRaises(RuntimeError):
                image.current(target)
        error = f"failed to request manifest head {target}: request failed: not found [http 404]: \n"
        run.return_value = subprocess.CompletedProcess([], 1, stderr=error)
        self.assertIsNone(image.current(target))

    @patch.object(subprocess, "run")
    @patch.object(image, "current")
    def test_promotion_and_idempotent_retry(self, current, run):
        current.side_effect = [None, DIGEST, None, DIGEST, DIGEST]
        for _ in range(2):
            image.promote(self.layout, DIGEST, VERSION)
        self.assertEqual(run.call_count, 3)
        self.assertEqual(run.call_args_list[0].args[0][-1], image.IMAGE + "@" + DIGEST)
        self.assertTrue(run.call_args_list[1].args[0][-1].endswith("linky_gate.py"))
        self.assertEqual(run.call_args.args[0][-2:], [image.IMAGE + "@" + DIGEST, image.IMAGE + ":" + VERSION])

    @patch.object(subprocess, "run")
    @patch.object(image, "current")
    def test_block_conflict_and_gate_drift(self, current, run):
        for states in [[OTHER], [None, OTHER], [None, DIGEST, OTHER]]:
            current.side_effect = states
            with self.assertRaises(ValueError):
                image.promote(self.layout, DIGEST, VERSION)
        current.side_effect = [None, DIGEST]
        run.side_effect = [None, subprocess.CalledProcessError(1, "gate")]
        with self.assertRaises(subprocess.CalledProcessError):
            image.promote(self.layout, DIGEST, VERSION)
        self.assertFalse(any(call.args[0][-1] == image.IMAGE + ":" + VERSION for call in run.call_args_list))

    def test_publication_boundary_and_runtime_files(self):
        candidate = (ROOT / ".github/workflows/linky-image.yml").read_text()
        self.assertNotIn("packages:", candidate)
        self.assertNotIn("pull_request", candidate)
        self.assertIn("branches: [release]", candidate)
        self.assertNotIn("id-token:", candidate.split("  sign:\n")[0])
        release = (ROOT / ".github/workflows/linky-release.yml").read_text()
        self.assertEqual(release.count("packages: write"), 1)
        self.assertIn("needs: [gate, prepare-image]", release)
        self.assertIn("group: linky-publish-" + "$" + "{{ needs.gate.outputs.tag }}", release)
        self.assertLess(release.index("Recheck pinned"), release.index("Promote verified"))
        build = (ROOT / "tools/ci/linky_build_image.sh").read_text()
        self.assertEqual(build.count('cp -R backend/resources "$context/backend/"'), 1)
        self.assertIn('cp deploy/docker-entrypoint.sh "$context/deploy/"', build)
        self.assertNotIn("--push", build)


if __name__ == "__main__":
    unittest.main()
