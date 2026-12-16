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
        for count in (1, 2, 4, 8):
            shards.measure(self.command, count, self.folder)
        baseline = (self.folder / "baseline.json").read_text()
        for name in ("TestA/子测试", "Example", "FuzzSeed/seed#0"):
            self.assertIn([name, "pass", 1], json.loads(baseline))

    def test_missing_and_failed(self):
        with self.assertRaisesRegex(RuntimeError, "分片不完整"):
            shards.run_shard(self.command, 1, 0, Counter(TestMissing=1))
        with patch.dict(os.environ, LINKY_FORCE_FAILURE="1"), redirect_stdout(io.StringIO()):
            with self.assertRaisesRegex(RuntimeError, "异常退出"):
                shards.measure(self.command, 2, self.folder)

    def test_interrupted_process(self):
        with self.assertRaisesRegex(RuntimeError, "异常退出"):
            shards.run_shard(["/bin/sh", "-c", "kill -TERM $$"], 1, 0, Counter(TestA=1))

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
        subprocess.run([sys.executable, script, "experiment"], cwd=root, env=env, check=True)
        self.assertEqual(len((root / "measurements").read_text().splitlines()), 4)


if __name__ == "__main__":
    unittest.main()
