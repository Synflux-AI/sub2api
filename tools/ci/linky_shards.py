"""复用 go test 编译的 service 测试程序，核对每片实际执行的用例。"""

from collections import Counter, deque
from concurrent.futures import ThreadPoolExecutor
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import time


SERVICE = Path(__file__).resolve().parents[2] / "backend/internal/service"


def inventory(binary):
    output = subprocess.check_output([binary, "-test.list=."], text=True)
    names = [line for line in output.splitlines() if re.fullmatch(r"(?:Test|Example|Fuzz)\w*", line)]
    if not names:
        raise RuntimeError("没有发现 service 测试")
    return names


def run_shard(command, count, index, expected):
    # 按 Unicode 码点数取余，避免列举名称超出 Linux 单个参数长度上限。
    pattern = f"^(.{{{count}}})*.{{{index}}}$"
    args = ["go", "tool", "test2json", "-t", *command, "-test.v=test2json"]
    if count > 1:
        args.append(f"-test.run={pattern}")
    results = Counter()
    tail = deque(maxlen=50)
    started = time.monotonic()
    completed = False
    with subprocess.Popen(args, stdout=subprocess.PIPE) as process:
        for line in process.stdout:
            event = json.loads(line)
            action = event["Action"]
            name = event.get("Test")
            if action == "output":
                tail.append(event["Output"])
            if name and action in ("run", "pass", "skip", "fail"):
                results[name, action] += 1
                if action == "fail":
                    print(name, "".join(tail), flush=True)
            if not name:
                completed = action == "pass"
    if process.returncode or not completed:
        raise RuntimeError(f"分片 {index} 异常退出：{process.returncode}，{''.join(tail)}")
    actual = Counter({name: n for (name, action), n in results.items() if action == "run" and "/" not in name})
    if not expected or actual != expected:
        raise RuntimeError(f"分片不完整：缺少 {expected - actual}，多出 {actual - expected}")
    return results, round(time.monotonic() - started, 2)


def measure(command, count, folder):
    start = time.monotonic()
    names = inventory(command[0])
    with ThreadPoolExecutor(max_workers=count) as pool:
        futures = [pool.submit(run_shard, command, count, i,
                               Counter(name for name in names if len(name) % count == i))
                   for i in range(count)]
        results = [future.result() for future in futures]
    events = sum((result for result, _ in results), Counter())
    snapshot = sorted((name, action, n) for (name, action), n in events.items())
    record = json.dumps(snapshot)
    baseline = folder / "baseline.json"
    if count == 1:
        baseline.write_text(record)
    with (folder / "measurements").open("a") as log:
        print(count, round(time.monotonic() - start, 2), [elapsed for _, elapsed in results],
              len(names), Counter(action for name, action in events.elements()),
              Counter(kind for kind in ("Test", "Example", "Fuzz") for name in names if name.startswith(kind)), file=log)
    if baseline.read_text() != record:
        old = Counter({(name, action): n for name, action, n in json.loads(baseline.read_text())})
        raise RuntimeError(f"用例结果不一致：{(old-events).most_common(10)}，{(events-old).most_common(10)}")


if __name__ == "__main__":
    folder = Path(os.environ["RUNNER_TEMP"])
    binary = folder / "linky-service.test"
    if sys.argv[1] == "experiment":
        os.chdir(SERVICE)
        failed = False
        for count in (2, 4, 8):
            try:
                measure(json.loads((folder / "command.json").read_text()), count, folder)
            except RuntimeError as error:
                print(count, error, flush=True)
                failed = True
        sys.exit(int(failed))
    elif Path.cwd() == SERVICE:
        shutil.copy2(sys.argv[1], binary)
        command = [str(binary), *sys.argv[2:]]
        (folder / "command.json").write_text(json.dumps(command))
        measure(command, 1, folder)
    else:
        os.execv(sys.argv[1], sys.argv[1:])
