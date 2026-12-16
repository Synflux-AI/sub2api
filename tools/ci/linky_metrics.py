"""把当前 job 的排队、缓存和 Go 包测试结果写入 Actions 摘要。"""

from datetime import datetime
import json
import os
from pathlib import Path
import re
import subprocess


def package_rows(lines):
    for line in lines:
        match = re.fullmatch(r"(ok|FAIL|\?)\s+(\S+)\s+(\d+\.\d+s|\(cached\)|\[.+?\])", line.strip())
        if match:
            status, package, elapsed = match.groups()
            yield f"| {package} | {status} | {elapsed} |"


def queue_seconds(job):
    created, started = (datetime.fromisoformat(job[key].replace("Z", "+00:00"))
                        for key in ("created_at", "started_at"))
    return (started - created).total_seconds()


def cache_status(hit, outcome):
    if outcome != "success":
        return outcome
    return {"true": "精确命中", "false": "前缀命中", "": "未命中"}[hit]


def summary(env):
    if "CACHE_HIT" in env:
        yield "构建缓存：" + cache_status(env["CACHE_HIT"], env["CACHE_OUTCOME"])
    for suite in ("unit", "integration"):
        path = Path(env["RUNNER_TEMP"]) / f"linky-{suite}.log"
        if path.exists():
            yield f"\n### {suite}\n\n| Go 包 | 状态 | 耗时或缓存 |\n|---|---|---|"
            with path.open(errors="replace") as log:
                yield from package_rows(log)
    endpoint = (f"repos/{env['GITHUB_REPOSITORY']}/actions/runs/{env['GITHUB_RUN_ID']}"
                f"/attempts/{env['GITHUB_RUN_ATTEMPT']}/jobs?per_page=100")
    data = json.loads(subprocess.check_output(["gh", "api", endpoint], timeout=15))
    job = next(item for item in data["jobs"] if item["name"] == env["GITHUB_JOB"])
    yield f"\nRunner 排队（任务创建至开始）：{queue_seconds(job):g} 秒"


if __name__ == "__main__":
    with open(os.environ["GITHUB_STEP_SUMMARY"], "a") as output:
        for line in summary(os.environ):
            print(line, file=output)
            print(line)
