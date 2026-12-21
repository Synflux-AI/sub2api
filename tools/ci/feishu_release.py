#!/usr/bin/env python3
"""汇总镜像发布各阶段的终态，合并标签说明与分组变更后发送飞书卡片。"""
from datetime import datetime, timezone
import json
import os
import re
import subprocess
import sys
from urllib.parse import quote

from feishu_notify import API, _get, button, markdown, post_feishu

US = "\x1f"  # git log 里 %x1f 分隔 subject 与 short sha

SECTIONS = (("feat", "✨ 功能"), ("fix", "🐛 修复"), ("perf", "⚡ 优化"), ("misc", "🧹 杂项"))

# 与原 Jenkinsfile 一致：feat(scope)!: msg / feat：msg 都要能解析
_CONVENTIONAL = re.compile(r"^(\w+)(?:\([^)]*\))?!?[:：]\s*")
_VERSION_PREFIX = re.compile(r"^\s*[vV]?\d[\w.\-]*\s*[:：]\s*")

NOTES_LIMIT = 300  # 飞书卡片能承载更多，但太长的说明在群里刷屏，截断更可读

COLOR = {"success": "green", "failure": "red", "cancelled": "grey"}
EMOJI = {"success": "✅", "failure": "❌", "cancelled": "🚫"}
STATUS = {"success": "镜像发布成功", "failure": "镜像发布失败", "cancelled": "镜像发布已取消"}


def strip_version_prefix(text):
    """去掉说明里冗余的版本号前缀（"v0.1.24: xxx" -> "xxx"），头部已经显示版本。"""
    return _VERSION_PREFIX.sub("", text or "").strip()


def usable_notes(body):
    """判断 tag 说明是不是人工写的发版说明；不是则返回空串，由调用方回退到 changelog。

    lightweight tag 的 body 是它所指提交的消息，典型形状是单行的 merge commit 标题
    或 conventional commit 标题——这些不能当发版说明用。多行内容一律认为是人工写的。
    """
    text = strip_version_prefix(body)
    if not text or re.fullmatch(r"(?:release\s+)?v?\d+(?:\.\d+)+", text, re.I):
        return ""
    lines = [ln for ln in text.splitlines() if ln.strip()]
    if len(lines) > 1:
        return text
    only = lines[0].strip()
    if only.startswith("Merge ") or _CONVENTIONAL.match(only):
        return ""
    return text


def group_commits(raw, cap=15):
    """四组分别截断，杂项保留原始提交类型。"""
    groups = {key: [] for key, _ in SECTIONS}
    groups["extra"] = {}
    for line in (raw or "").splitlines():
        if US not in line:
            continue
        subject, _, sha = line.rpartition(US)
        m = _CONVENTIONAL.match(subject)
        kind = m.group(1).lower() if m else ""
        if kind in ("feat", "fix", "perf"):
            subject = subject[m.end():].strip()
        else:
            kind = "misc"
        groups[kind].append({"sha": sha.strip(), "msg": subject})
    for key, _ in SECTIONS:
        if len(groups[key]) > cap:
            groups["extra"][key] = len(groups[key]) - cap
            groups[key] = groups[key][:cap]
    return groups


def _changelog_elements(groups, limit):
    """渲染自动 changelog。

    提交使用单列列表而不是固定宽度的双栏。飞书在窄屏上会压缩固定列，导致
    短 SHA 被拆成多行；行内代码可以保持 SHA 完整，同时让提交说明自然换行。
    """
    elements = []
    for key, title in SECTIONS:
        items = groups.get(key) or []
        if not items:
            continue
        lines = [f"**{title}**"]
        lines.extend(f"- `{it['sha']}` {it['msg'][:limit]}" for it in items)
        extra = (groups.get("extra") or {}).get(key, 0)
        if extra:
            lines.append(f"- …还有 {extra} 条")
        elements.append(markdown("\n".join(lines)))
    return elements


STAGES = {"gate": "发布校验", "update-version": "更新版本", "build-frontend": "前端构建",
          "prepare-image": "镜像验证与构建", "release": "镜像发布"}


def release_result(stages, cancelled=False, jobs=()):
    # 两个前置阶段并行，优先按完成时间选择首败，API 不可用时按流水线顺序。
    ends = {job["name"]: job.get("completed_at") for job in jobs}
    results = {name: stages.get(name, {}).get("result") for name in STAGES}
    failed = [name for name, result in results.items() if result == "failure"]
    if failed:
        first = min(failed, key=lambda name: ends.get(name) or "~")
        return "failure", STAGES[first]
    if cancelled or "cancelled" in results.values():
        return "cancelled", ""
    for name, result in results.items():
        if result != "success":
            return "failure", STAGES[name] + "未完成"
    return "success", ""


def build_release_card(ctx, result, notes, groups):
    tag = ctx["tag"]
    version = tag.removeprefix("v")
    title = f"sub2api {tag} · {STATUS[result]} {EMOJI[result]}"
    meta = []
    if ctx.get("failure"):
        title += f"（{ctx['failure']}）"
        meta.append(f"💥 **失败阶段**：{ctx['failure']}")
    for key, label in (("tagger", "👤 发版人（tag）"), ("contributors", "✍️ 贡献者"), ("trigger", "🔔 触发")):
        if ctx.get(key):
            meta.append(f"**{label}**：{ctx[key][:120]}")
    span = f"{ctx['prev_tag']} → " if ctx.get("prev_tag") else ""
    sha = ctx.get("sha", "")
    suffix = f" `{sha[:9]}`" if sha else ""
    meta.append(f"🏷️ **版本**：{span}**{tag}**{suffix}")
    if result == "success":
        meta.append("🐳 **镜像**")
        if ctx.get("dockerhub_image"):
            meta.append(f"- Docker Hub: `docker pull {ctx['dockerhub_image']}:{version}`")
        meta.append(f"- GHCR: `docker pull {ctx['ghcr_image']}:{version}`")
    meta.append(f"🌍 **环境**：GHCR · linux/amd64 · Run #{ctx.get('run_number', '—')}")
    if ctx.get("duration"):
        meta.append(f"⏱️ **耗时**：{ctx['duration']}")
    if result == "success":
        meta.append("🚀 **验收**：GoReleaser 发布完成，镜像已推送至 GHCR")

    repo_url = f"https://github.com/{ctx['repo']}"
    ref = quote(tag, safe="")
    buttons = []
    if ctx.get("run_url"):
        buttons.append(button("查看发布", ctx["run_url"], "primary"))
    buttons.append(button("查看 Release", f"{repo_url}/releases/tag/{ref}"))
    if ctx.get("prev_tag"):
        prev = quote(ctx["prev_tag"], safe="")
        buttons.append(button("查看变更", f"{repo_url}/compare/{prev}...{ref}"))
    elif sha:
        buttons.append(button("查看提交", f"{repo_url}/commit/{sha}"))

    elements = []
    if notes:
        body = notes if len(notes) <= NOTES_LIMIT else notes[:NOTES_LIMIT] + " …"
        elements.extend([markdown(f"📌 **发版说明**\n{body}"), {"tag": "hr"}])
    # 自定义机器人请求体上限为 20 KB，长中文摘要按整张卡片的实际字节数收缩。
    for limit in (120, 60, 30):
        content = elements.copy()
        changes = _changelog_elements(groups or {}, limit)
        if changes:
            content.extend(changes + [{"tag": "hr"}])
        content.extend([markdown("\n".join(meta)), {"tag": "action", "actions": buttons}])
        payload = {
            "msg_type": "interactive",
            "card": {
                "config": {"wide_screen_mode": True},
                "header": {"template": COLOR[result], "title": {"tag": "plain_text", "content": title}},
                "elements": content,
            },
        }
        if len(json.dumps(payload, ensure_ascii=False).encode()) < 20000:
            break
    return payload


def git(*args):
    return subprocess.check_output(["git", *args], text=True, errors="replace").strip()


def collect_changes(ctx):
    ref = "refs/tags/" + ctx["tag"]
    sha = git("rev-parse", "--verify", ref + "^{commit}")
    ctx["sha"] = sha
    previous = subprocess.run(
        ["git", "describe", "--tags", "--abbrev=0", sha + "^"],
        capture_output=True, text=True,
    ).stdout.strip()
    ctx["prev_tag"] = previous
    revision = f"refs/tags/{previous}..{sha}" if previous else sha
    authors = git("log", "--no-merges", "--format=%an", revision).splitlines()
    ctx["contributors"] = "、".join(dict.fromkeys(authors))
    notes = ""
    if git("cat-file", "-t", ref) == "tag":
        ctx["tagger"] = git("for-each-ref", "--format=%(taggername)", ref)
        body = git("for-each-ref", "--format=%(contents:body)", ref)
        notes = usable_notes(body or git("for-each-ref", "--format=%(contents:subject)", ref))
    return notes, group_commits(git("log", "--no-merges", "--format=%s%x1f%h", revision))


def main():
    hook = os.environ.get("FEISHU_WEBHOOK", "").strip()
    if not hook:
        print("FEISHU_WEBHOOK 未配置，跳过飞书发版通知")
        return 0
    repo = os.environ["GH_REPO"]
    ctx = {
        "tag": os.environ["TAG"],
        "repo": repo,
        "run_url": os.environ["RUN_URL"],
        "run_number": os.environ["GITHUB_RUN_NUMBER"],
        "ghcr_image": f"ghcr.io/{repo.lower()}",
        "dockerhub_image": os.environ.get("DOCKERHUB_IMAGE", "").strip(),
        "trigger": f"{os.environ['GITHUB_TRIGGERING_ACTOR']} · {os.environ['GITHUB_EVENT_NAME']}",
    }
    jobs = []
    try:
        run = os.environ["GITHUB_RUN_ID"]
        attempt = os.environ["GITHUB_RUN_ATTEMPT"]
        url = f"{API}/repos/{repo}/actions/runs/{run}/attempts/{attempt}/jobs"
        jobs = _get(url, os.environ["GH_TOKEN"])["jobs"]
        start = min(job["started_at"] for job in jobs if job.get("started_at"))
        elapsed = datetime.now(timezone.utc) - datetime.fromisoformat(start.replace("Z", "+00:00"))
        minutes, seconds = divmod(int(elapsed.total_seconds()), 60)
        ctx["duration"] = f"{minutes} 分 {seconds} 秒"
    except (OSError, KeyError, ValueError):
        print("无法读取任务时间，按阶段顺序汇总")
    result, ctx["failure"] = release_result(
        json.loads(os.environ["STAGES"]), os.environ.get("CANCELLED") == "true", jobs
    )
    try:
        notes, groups = collect_changes(ctx)
    except (OSError, subprocess.CalledProcessError):
        print("标签信息不可用，仅发送发布结果")
        notes, groups = "", {}
    status, body = post_feishu(hook, build_release_card(ctx, result, notes, groups))
    print(f"结果={result} 飞书响应 {status}，业务码={json.loads(body).get('code')}")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except Exception as exc:
        print(f"飞书发版通知失败（已忽略）：{type(exc).__name__}")
