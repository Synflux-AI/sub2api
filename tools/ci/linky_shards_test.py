from collections import Counter
from contextlib import redirect_stdout
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

import linky_shards as shards


FIXTURE = """package fixture

import (
    "fmt"
    "os"
    "testing"
)

func TestA(t *testing.T) {
    t.Run("子测试", func(t *testing.T) { t.Parallel() })
    if os.Getenv("LINKY_FORCE_FAILURE") != "" { t.Fatal("expected failure") }
}
func TestAB(t *testing.T) { t.Skip() }
func TestABC(t *testing.T) {}
func TestABCD(t *testing.T) {}
func TestABCDE(t *testing.T) {}
func TestABCDEF(t *testing.T) {}
func TestABCDEFG(t *testing.T) {}
func TestABCDEFGH(t *testing.T) {}
func FuzzSeed(f *testing.F) {
    f.Add(1)
    f.Fuzz(func(t *testing.T, i int) {})
}
func Example() {
    fmt.Println("ok")
    // Output: ok
}
func BenchmarkIgnore(b *testing.B) { b.Fatal() }
"""


class ShardTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        temp = tempfile.TemporaryDirectory()
        cls.addClassCleanup(temp.cleanup)
        cls.folder = Path(temp.name)
        source = cls.folder / "fixture_test.go"
        source.write_text(FIXTURE)
        binary = cls.folder / "fixture.test"
        subprocess.run(["go", "test", "-c", "-o", binary, source], check=True, cwd=shards.SERVICE)
        cls.command = [str(binary), "-test.count=1", "-test.paniconexit0"]

    def test_equivalence(self):
        output = subprocess.check_output(["go", "tool", "test2json", *self.command, "-test.v=test2json"])
        actual = shards.run_service(self.command)
        baseline = {action: Counter() for action in ("run", "pass", "skip", "fail")}
        for line in output.splitlines():
            event = json.loads(line)
            if event.get("Test") and event["Action"] in baseline:
                baseline[event["Action"]][event["Test"]] += 1
        self.assertEqual(actual, baseline)
        self.assertEqual(actual["skip"], Counter(TestAB=1))
        for name in ("TestA/子测试", "Example", "FuzzSeed/seed#0"):
            self.assertEqual(actual["pass"][name], 1)

    def test_identity_and_counts(self):
        for action in ("pass", "skip", "fail"):
            events = {key: Counter() for key in ("run", "pass", "skip", "fail")}
            events["run"].update(["TestA", "TestA/one"])
            events["pass"]["TestA"] = 1
            events[action]["TestA/two"] = 1
            with self.assertRaisesRegex(RuntimeError, "测试结果异常"):
                shards.validate(events, Counter(TestA=1))
            del events[action]["TestA/two"]
            events[action]["TestA/one"] = 2
            with self.assertRaisesRegex(RuntimeError, "测试结果异常"):
                shards.validate(events, Counter(TestA=1))

    def test_workflow_requires_completion(self):
        workflow = shards.SERVICE.parents[2] / ".github/workflows/linky-ci.yml"
        unit = workflow.read_text().split("\n  unit:\n")[1].split("\n  integration:\n")[0]
        self.assertIn("GOFLAGS: -count=1", unit)
        self.assertIn('go test -tags=unit -exec "python3 $GITHUB_WORKSPACE/tools/ci/linky_shards.py" ./...', unit)
        check = unit.split("- name: Verify service test completion")[1].split("- name:")[0]
        script = check.split("run: |\n")[1]
        with tempfile.TemporaryDirectory() as tmp:
            for content in (None, "", "done"):
                if content is not None:
                    (Path(tmp) / "linky-service-results").write_text(content)
                result = subprocess.run(["bash", "-e", "-c", script], env={"RUNNER_TEMP": tmp}, capture_output=True)
                self.assertEqual(result.returncode == 0, bool(content))

    def test_missing_and_failed(self):
        with self.assertRaisesRegex(RuntimeError, "分片不完整"):
            shards.run_shard(self.command, 0, Counter(TestMissing=1))
        with patch.dict(os.environ, LINKY_FORCE_FAILURE="1"), redirect_stdout(io.StringIO()):
            with self.assertRaisesRegex(RuntimeError, "异常退出"):
                shards.run_service(self.command)

    def test_interrupted_process(self):
        with self.assertRaisesRegex(RuntimeError, "异常退出"):
            shards.run_shard(["/bin/sh", "-c", "kill -TERM $$"], 0, Counter(TestA=1))

    def test_other_packages(self):
        wrapper = [sys.executable, shards.__file__, "/bin/sh", "-c", 'exit "$1"', "sh"]
        for code in (0, 17):
            result = subprocess.run([*wrapper, str(code)], cwd=self.folder,
                                    env=dict(os.environ, RUNNER_TEMP=str(self.folder)))
            self.assertEqual(result.returncode, code)

    def test_go_entrypoint(self):
        root = self.folder / "workspace"
        script = root / "tools/ci/linky_shards.py"
        script.parent.mkdir(parents=True)
        shutil.copy2(shards.__file__, script)
        backend = root / "backend"
        service = backend / "internal/service"
        service.mkdir(parents=True)
        (service / "fixture_test.go").write_text(FIXTURE)
        (backend / "go.mod").write_text("module example.org/fixture\n\ngo 1.23\n")
        (backend / "other_test.go").write_text(FIXTURE)
        env = dict(os.environ, RUNNER_TEMP=str(root), GOFLAGS="-count=1")
        output = subprocess.check_output(
            ["go", "test", "-tags=unit", "-exec", f'python3 "{script}"', "./..."],
            cwd=backend, env=env, text=True)
        self.assertEqual(output.count("ok  "), 2)
        summary = json.loads((root / "linky-service-results").read_text())
        self.assertEqual(summary, {"run": 12, "pass": 11, "skip": 1, "fail": 0})


if __name__ == "__main__":
    unittest.main()
