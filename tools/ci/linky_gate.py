"""仅信任目标提交在 release 主线上的 Linky push 运行。"""

import json
import os
import re
import subprocess
import time


REQUIRED = {
    "linky-ci.yml": {"shell", "test", "frontend", "golangci-lint"},
    "linky-security-scan.yml": {"backend-security", "frontend-security"},
}


def api(path):
    data = subprocess.check_output(
        ["gh", "api", f"repos/{os.environ['GITHUB_REPOSITORY']}/{path}"], timeout=20
    )
    return json.loads(data)


def git(*args):
    return subprocess.check_output(["git", *args], text=True, timeout=60).strip()


def resolve(tag):
    if not re.fullmatch(r"v[0-9]+(?:\.[0-9]+){2,3}", tag):
        raise ValueError("版本标签格式错误")
    ref = f"refs/tags/{tag}"
    # 显式读取远端标签对象，保留附注，同时拒绝同名分支和已删除的标签。
    git("fetch", "--no-tags", "origin", f"+{ref}:{ref}",
        "+refs/heads/release:refs/remotes/origin/release")
    sha = git("rev-parse", ref + "^{commit}")
    git("merge-base", "--is-ancestor", sha, "refs/remotes/origin/release")
    if os.environ["GITHUB_EVENT_NAME"] == "push":
        if ref != os.environ["GITHUB_REF"] or sha != os.environ["GITHUB_SHA"]:
            raise ValueError("标签与触发提交不符")
    elif os.environ["GITHUB_EVENT_NAME"] != "workflow_dispatch":
        raise ValueError("未知发布入口")
    return sha, git("rev-parse", ref)


def latest(workflow, sha):
    result = api(f"actions/workflows/{workflow}/runs?branch=release&event=push&head_sha={sha}&per_page=100")
    runs = result["workflow_runs"]
    if not runs or len(runs) != result["total_count"]:
        raise ValueError(f"{workflow} 缺少完整运行记录")
    run = max(runs, key=lambda item: item["run_number"])
    if (run["path"] != f".github/workflows/{workflow}" or run["head_sha"] != sha
            or run["event"] != "push" or run["head_branch"] != "release"
            or run["head_repository"]["full_name"] != os.environ["GITHUB_REPOSITORY"]):
        raise ValueError(f"{workflow} 运行来源不符")
    return run


def passed(workflow, run):
    if run["status"] in {"queued", "in_progress", "waiting", "pending", "requested"}:
        return False
    if run["status"] != "completed" or run["conclusion"] != "success":
        raise ValueError(f"{workflow} 未通过，运行 {run['id']}")
    # latest 保留局部重跑时未重跑的成功项。禁止把不同 run 的绿灯拼在一起。
    result = api(f"actions/runs/{run['id']}/jobs?filter=latest&per_page=100")
    jobs = result["jobs"]
    if len(jobs) != result["total_count"] or not any(
        job["run_attempt"] == run["run_attempt"] for job in jobs
    ):
        raise ValueError(f"{workflow} 运行尝试不完整")
    for name in REQUIRED[workflow]:
        matches = [job for job in jobs if job["name"] == name]
        if len(matches) != 1:
            raise ValueError(f"{name} 缺失或重复")
        job = matches[0]
        if (job["run_id"] != run["id"] or job["head_sha"] != run["head_sha"]
                or not 1 <= job["run_attempt"] <= run["run_attempt"]
                or job["status"] != "completed" or job["conclusion"] != "success"):
            raise ValueError(f"{name} 未通过")
    return True


def verify(tag, expected):
    deadline = time.monotonic() + 1500
    while time.monotonic() < deadline:
        checks = [passed(name, latest(name, expected[0])) for name in REQUIRED]
        if all(checks):
            if resolve(tag) != expected:
                raise ValueError("标签对象已改变")
            if time.monotonic() < deadline:
                return
            break
        time.sleep(30)
    raise TimeoutError("等待主线检查超时")


if __name__ == "__main__":
    tag = os.environ["TAG"]
    target = resolve(tag)
    if "PINNED_SHA" in os.environ:
        if target != (os.environ["PINNED_SHA"], os.environ["PINNED_OBJECT"]):
            raise ValueError("标签已漂移")
        if git("rev-parse", "HEAD") != target[0]:
            raise ValueError("构建提交不符")
    verify(tag, target)
    with open(os.environ["GITHUB_OUTPUT"], "a") as output:
        print(f"sha={target[0]}\nobject={target[1]}\ntag={tag}", file=output)
