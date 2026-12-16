#!/usr/bin/env bash
# 只有完整验签和解包成功才将前端目录移入工作区。重跑直接使用源码。
set -euo pipefail

destination=backend/internal/web/dist
if [[ "$GITHUB_RUN_ATTEMPT" != 1 ]]; then
  reason='发布重跑，跳过候选'
else
  stage=$(mktemp -d "$RUNNER_TEMP/linky-candidate.XXXXXXXX")
  trap 'rm -rf -- "$stage"' EXIT
  if (cd "$stage" && timeout --kill-after=10s 240s python3 -I "$RUNNER_TEMP/linky_candidate.py"); then
    test ! -e "$destination"
    mv "$stage/dist" "$destination"
    echo 'hit=true' >> "$GITHUB_OUTPUT"
    exit 0
  else
    status=$?
    case "$status" in
      3) reason='候选缺失、已过期或尚未完成' ;;
      124) reason='候选验证超时' ;;
      130|137|143) exit "$status" ;;
      *) reason='候选下载、验签或解包失败，已拒绝候选' ;;
    esac
  fi
fi

echo "::warning::${reason}，将从已校验提交 $TARGET_SHA 重新构建前端"
test "$(git rev-parse HEAD)" = "$TARGET_SHA"
changes=$(git status --porcelain --untracked-files=all)
test -z "$changes"
test ! -e "$destination"
echo 'hit=false' >> "$GITHUB_OUTPUT"
