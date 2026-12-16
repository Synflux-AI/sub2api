"""通过 go test -exec 让 service 的四个进程共用一次编译，其他包原样执行。"""

from collections import Counter, deque
from concurrent.futures import ThreadPoolExecutor
import json
import os
from pathlib import Path
import re
import subprocess
import sys


SERVICE = Path(__file__).resolve().parents[2] / "backend/internal/service"
SHARDS = 4


def inventory(binary):
    output = subprocess.check_output([binary, "-test.list=."], text=True)
    names = [line for line in output.splitlines() if re.fullmatch(r"(?:Test|Example|Fuzz)\w*", line)]
    if not names or len(names) != len(set(names)):
        raise RuntimeError("service 测试清单为空或有重复")
    return names


def validate(events, expected):
    runs = events["run"]
    actual = Counter({name: n for name, n in runs.items() if "/" not in name})
    if not expected or actual != expected:
        raise RuntimeError(f"分片不完整：缺少 {expected - actual}，多出 {actual - expected}")
    finished = events["pass"] + events["skip"]
    if events["fail"] or runs != finished:
        raise RuntimeError(f"测试结果异常：失败 {events['fail']}，缺少 {runs - finished}，多出 {finished - runs}")


def run_shard(command, index, expected):
    # 仅匹配顶层名称。Go 的点和 Python 的 len 均按 Unicode 码点计数，子测试随父用例运行。
    pattern = f"^(.{{{SHARDS}}})*.{{{index}}}$"
    args = ["go", "tool", "test2json", *command, "-test.v=test2json", f"-test.run={pattern}"]
    events = {action: Counter() for action in ("run", "pass", "skip", "fail")}
    tail = deque(maxlen=50)
    completed = False
    with subprocess.Popen(args, stdout=subprocess.PIPE) as process:
        for line in process.stdout:
            event = json.loads(line)
            action = event["Action"]
            name = event.get("Test")
            if action == "output":
                tail.append(event["Output"])
            if name and action in events:
                events[action][name] += 1
                if action == "fail":
                    print(name, "".join(tail), flush=True)
            if not name:
                completed = action == "pass"
    if process.returncode or not completed:
        raise RuntimeError(f"分片 {index} 异常退出：{process.returncode}，{''.join(tail)}")
    validate(events, expected)
    return events


def run_service(command):
    names = inventory(command[0])
    groups = [Counter() for _ in range(SHARDS)]
    for name in names:
        groups[len(name) % SHARDS][name] += 1
    with ThreadPoolExecutor(max_workers=SHARDS) as pool:
        futures = [pool.submit(run_shard, command, index, group) for index, group in enumerate(groups)]
        results = [future.result() for future in futures]
    return {action: sum((result[action] for result in results), Counter()) for action in results[0]}


if __name__ == "__main__":
    if Path.cwd() != SERVICE:
        os.execv(sys.argv[1], sys.argv[1:])
    events = run_service(sys.argv[1:])
    summary = {action: sum(counts.values()) for action, counts in events.items()}
    path = Path(os.environ["RUNNER_TEMP"]) / "linky-service-results"
    path.write_text(json.dumps(summary) + "\n")
