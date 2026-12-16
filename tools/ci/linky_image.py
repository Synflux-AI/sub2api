"""验证单平台 OCI 归档，在只读作业中实测二进制，在发布作业中按摘要复制。"""

import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tarfile
import tempfile

from linky_candidate import REPO, digest, restore


IMAGE = "ghcr.io/synflux-ai/sub2api"
WORKFLOW = ".github/workflows/linky-image.yml"
MANIFEST = "application/vnd.oci.image.manifest.v1+json"


def blob(layout, descriptor):
    value = descriptor["digest"]
    if not re.fullmatch(r"sha256:[0-9a-f]{64}", value) or descriptor.get("urls"):
        raise ValueError("要求本地完整 SHA-256 描述符")
    path = layout / "blobs/sha256" / value[7:]
    if path.stat().st_size != descriptor["size"] or digest(path) != value[7:]:
        raise ValueError("OCI 内容摘要不符")
    return path


def validate(archive, layout, sha, version):
    # 仅读取 OCI 索引及内容寻址的文件，忽略 Docker 兼容清单。
    with tarfile.open(archive, "r:") as bundle:
        for member in bundle:
            name = member.name.removeprefix("./")
            if name in {"index.json", "oci-layout"} or re.fullmatch(r"blobs/sha256/[0-9a-f]{64}", name):
                if not member.isfile() or (layout / name).exists():
                    raise ValueError("无效或重复的 OCI 文件")
                bundle.extract(member, layout, filter="data")
    entry, = json.loads((layout / "index.json").read_bytes())["manifests"]
    if entry["mediaType"] != MANIFEST:
        raise ValueError("要求单一 OCI 镜像清单")
    manifest = json.loads(blob(layout, entry).read_bytes())
    config = json.loads(blob(layout, manifest["config"]).read_bytes())
    if not manifest["layers"] or manifest["mediaType"] != MANIFEST:
        raise ValueError("无效的 OCI 清单")
    for layer in manifest["layers"]:
        blob(layout, layer)
    labels = config["config"]["Labels"]
    if (config["os"] != "linux" or config["architecture"] != "amd64"
            or labels["org.opencontainers.image.version"] != version
            or labels["org.opencontainers.image.revision"] != sha
            or labels["org.opencontainers.image.source"] != f"https://github.com/{REPO}"):
        raise ValueError("OCI 平台、版本、提交或来源不符")
    return entry["digest"], manifest["config"]["digest"]


def check_binary(layout, manifest, config, sha, version):
    load = layout.parent / "load.tar"
    subprocess.run(["regctl", "image", "export", f"ocidir://{layout}@{manifest}",
                    str(load), "--name", "linky-check:local"], check=True, timeout=90)
    subprocess.run(["docker", "load", "--input", str(load)], check=True, timeout=120)
    # Docker 经典存储使用 config ID，containerd 存储可能返回 manifest ID。
    image_id = subprocess.check_output([
        "docker", "image", "inspect", "linky-check:local", "--format", "{{.Id}}",
    ], text=True, timeout=30).strip()
    if image_id not in {config, manifest}:
        raise ValueError("载入镜像的 ID 不符")
    result = subprocess.check_output([
        "docker", "run", "--rm", "--pull=never", "--network=none", "--read-only",
        "--cap-drop=ALL", "--security-opt=no-new-privileges", "--user=1000:1000",
        "--platform=linux/amd64", "--entrypoint=/app/sub2api", image_id, "-version",
    ], text=True, stderr=subprocess.STDOUT, timeout=30)
    if not re.search(r"(?:^|\s)Sub2API " + re.escape(version) + r" \(commit: " + sha +
                     r", built: [^)]+\)(?:\t.*)?\s*$", result):
        raise ValueError("实际二进制版本或提交不符")


def current(target):
    result = subprocess.run(["regctl", "manifest", "head", target], capture_output=True,
                            text=True, timeout=45)
    if result.returncode:
        # 只把明确的清单 404 视为缺失，鉴权、网络或未知错误全部阻止写入。
        if result.stderr.strip() == f"failed to request manifest head {target}: request failed: not found [http 404]:":
            return None
        raise RuntimeError("读取正式镜像摘要失败")
    return result.stdout.strip()


def promote(layout, manifest, version):
    target = f"{IMAGE}:{version}"
    pinned = f"{IMAGE}@{manifest}"
    existing = current(target)
    if existing is None:
        # 先按 digest 上传，最终绑定版本前再次检查，缩短竞争窗口。
        subprocess.run(["regctl", "image", "copy", f"ocidir://{layout}@{manifest}", pinned],
                       check=True, timeout=600)
        if current(pinned) != manifest:
            raise ValueError("注册表镜像摘要不符")
        # 大镜像传输期间标签和检查可能改变，绑定正式版本前再读一次。
        subprocess.run([sys.executable, str(Path(__file__).with_name("linky_gate.py"))], check=True)
        existing = current(target)
        if existing is None:
            subprocess.run(["regctl", "image", "copy", pinned, target], check=True, timeout=90)
            existing = current(target)
    if existing != manifest:
        raise ValueError("正式版本已指向不同摘要，禁止覆盖")
    print(f"{target} 已确认，{pinned}")
    with open(os.environ["GITHUB_STEP_SUMMARY"], "a") as output:
        print(f"人工部署镜像 {pinned}", file=output)


def main(mode):
    sha = os.environ["TARGET_SHA"]
    version = os.environ["VERSION"]
    if (os.environ["GITHUB_REPOSITORY"] != REPO or not re.fullmatch(r"[0-9a-f]{40}", sha)
            or not re.fullmatch(r"[0-9]+(?:\.[0-9]+){2,3}", version)):
        raise ValueError("目标不符")
    archive = Path(os.environ["RUNNER_TEMP"]) / "image.tar"
    with tempfile.TemporaryDirectory(dir=archive.parent) as directory:
        stage = Path(directory)
        layout = stage / "oci"
        layout.mkdir()
        if mode == "restore":
            source = stage / "image.tar"
            if not restore(sha, source, WORKFLOW, "linky-image"):
                raise SystemExit(3)
        else:
            source = archive
        manifest, config = validate(source, layout, sha, version)
        if mode == "publish":
            if manifest != os.environ["EXPECTED_DIGEST"]:
                raise ValueError("待晋升摘要与只读作业不符")
            promote(layout, manifest, version)
            return
        check_binary(layout, manifest, config, sha, version)
        if mode == "restore":
            source.replace(archive)
        with open(os.environ["GITHUB_OUTPUT"], "a") as output:
            print(f"digest={manifest}", file=output)


if __name__ == "__main__":
    mode, = sys.argv[1:]
    if mode not in {"restore", "verify", "publish"}:
        raise ValueError("未知操作")
    main(mode)
