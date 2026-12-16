"""仅为可丢弃的 OCI 制品预测版本。不会创建或更新任何引用。"""

import os
from pathlib import Path
import re
import subprocess


# 人工核对过的官方附注标签对象及剥离后的提交。新上游基线需单独确认。
BASES = {
    "0.2.29": ("741b541585a3a2f894c62f60d442323a41835584",
               "b0d97176144fddc6e860a011bb43e10397650165"),
}
UPSTREAM = "https://github.com/Wei-Shaw/sub2api.git"


def refs(remote, pattern):
    output = subprocess.check_output(["git", "ls-remote", "--tags", remote, pattern],
                                     text=True, timeout=30)
    return {ref.removeprefix("refs/tags/"): sha for sha, ref in
            (line.split() for line in output.splitlines())}


def ancestor(commit, sha):
    subprocess.run(["git", "merge-base", "--is-ancestor", commit, sha], check=True, timeout=30)


def predict(base, sha):
    if base not in BASES:
        raise ValueError("上游基线未经核对")
    tag = "v" + base
    official = refs(UPSTREAM, tag + "*")
    obj, commit = BASES[base]
    if (official.get(tag), official.get(tag + "^{}")) != (obj, commit):
        raise ValueError("官方上游标签不符")
    ancestor(commit, sha)
    local = refs("origin", "v*")
    if tag in local and (local[tag], local.get(tag + "^{}")) != (obj, commit):
        raise ValueError("本仓同名基线冲突")
    numbers = []
    for name, target in local.items():
        if re.fullmatch(r"v[0-9]+(?:\.[0-9]+){2,3}", name):
            parts = name[1:].split(".")
            if tuple(map(int, parts[:3])) > tuple(map(int, base.split("."))):
                raise ValueError("已有更新基线")
            if name.startswith(tag + "."):
                number = int(parts[3])
                if number < 1 or str(number) != parts[3]:
                    raise ValueError("四段版本不规范")
                ancestor(local.get(name + "^{}", target), sha)
                numbers.append(number)
    if not numbers:
        raise ValueError("缺少本仓四段发版记录")
    return f"{base}.{max(numbers) + 1}"


if __name__ == "__main__":
    try:
        version = predict(Path("backend/cmd/server/VERSION").read_text().strip(), os.environ["GITHUB_SHA"])
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        print(f"::warning::跳过镜像预测，无法确认版本依据（{type(error).__name__}）")
    else:
        with open(os.environ["GITHUB_OUTPUT"], "a") as output:
            print(f"version={version}", file=output)
