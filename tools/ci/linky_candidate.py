"""仅复用 release push 在 GitHub 托管环境签名的前端包。"""

import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tarfile
import zipfile


REPO = "Synflux-AI/sub2api"
WORKFLOW = ".github/workflows/linky-candidate.yml"
ARCHIVE = "frontend.tar.gz"


def metadata(path):
    return json.loads(subprocess.check_output(
        ["gh", "api", f"repos/{REPO}/{path}"], timeout=30))


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def candidate(sha, workflow=WORKFLOW, prefix="linky-frontend"):
    # 历史提交可能没有这个工作流。从仓库运行列表区分缺席与 API 错误。
    result = metadata(f"actions/runs?branch=release&event=push&head_sha={sha}&per_page=100")
    if len(result["workflow_runs"]) != result["total_count"]:
        raise ValueError("候选运行记录不完整")
    runs = [run for run in result["workflow_runs"] if run["path"] == workflow]
    if not runs:
        return None
    run = max(runs, key=lambda item: item["run_number"])
    if (run["event"] != "push" or run["head_branch"] != "release"
            or run["head_sha"] != sha or run["head_repository"]["full_name"] != REPO):
        raise ValueError("候选运行来源不符")
    if run["status"] in {"queued", "in_progress", "waiting", "pending", "requested"}:
        return None
    if run["status"] != "completed" or run["conclusion"] != "success":
        raise ValueError("候选构建或签名未成功")
    name = f"{prefix}-{sha}"
    result = metadata(f"actions/runs/{run['id']}/artifacts?name={name}")
    if result["total_count"] == 0 and not result["artifacts"]:
        return None  # 保留期结束后 GitHub 会清理制品记录。
    if result["total_count"] != 1 or len(result["artifacts"]) != 1:
        raise ValueError("缺少唯一候选制品")
    artifact = result["artifacts"][0]
    source = artifact["workflow_run"]
    if (artifact["name"] != name or source["id"] != run["id"]
            or source["head_sha"] != sha or source["head_branch"] != "release"):
        raise ValueError("候选制品来源不符")
    if artifact["expired"]:
        return None
    return artifact


def restore(sha, archive, workflow=WORKFLOW, prefix="linky-frontend"):
    artifact = candidate(sha, workflow, prefix)
    if artifact is None:
        return False
    package = archive.with_suffix(".zip")
    with package.open("wb") as stream:
        subprocess.run(["gh", "api", f"repos/{REPO}/actions/artifacts/{artifact['id']}/zip"],
                       stdout=stream, check=True, timeout=120)
    if artifact["digest"] != "sha256:" + digest(package):
        raise ValueError("候选 ZIP 摘要不符")
    with zipfile.ZipFile(package) as bundle:
        if bundle.namelist() != [archive.name]:
            raise ValueError("候选文件清单不符")
        with bundle.open(archive.name) as source, archive.open("wb") as target:
            shutil.copyfileobj(source, target)
    subprocess.run([
        "gh", "attestation", "verify", str(archive), "--repo", REPO,
        "--cert-identity", f"https://github.com/{REPO}/{workflow}@refs/heads/release",
        "--source-ref", "refs/heads/release", "--source-digest", sha,
        "--deny-self-hosted-runners",
    ], check=True, timeout=120)
    print(f"候选 {artifact['id']} 已验签，sha256:{digest(archive)}")
    return True


def unpack(archive, destination):
    if destination.exists() and any(destination.iterdir()):
        raise ValueError("前端输出目录非空")
    with tarfile.open(archive, "r:gz") as bundle:
        for member in bundle:
            if not (member.isfile() or member.isdir()):
                raise ValueError("前端包包含特殊文件")
            bundle.extract(member, destination, filter="data")
    index = destination / "index.html"
    if not index.is_file() or not index.stat().st_size:
        raise ValueError("前端入口缺失或为空")


if __name__ == "__main__":
    # 调用方提供独立临时目录，候选校验和解包均在此完成。
    archive = Path(ARCHIVE)
    sha = os.environ["TARGET_SHA"]
    if os.environ["GITHUB_REPOSITORY"] != REPO or not re.fullmatch("[a-f0-9]{40}", sha):
        raise ValueError("发布目标错误")
    if not restore(sha, archive):
        raise SystemExit(3)
    unpack(archive, Path("dist"))
