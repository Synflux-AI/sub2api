#!/bin/sh
# 验证 docker-entrypoint.sh 对 /app/payload-spool 的处理：
#   - 目录存在（已挂载 volume）→ 以 root 启动时 chown 给 sub2api；
#   - 目录不存在 → 不创建（未挂载时让应用侧计 write_error 并在管理台告警，
#     而不是静默写进容器可写层）。
# 通过把脚本中的 /app/ 重写到临时目录、并用桩命令替换 id/chown/su-exec 来运行真实脚本。
set -eu

repo_root=$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)
cd "$repo_root"

fail() {
  printf 'docker entrypoint payload spool test failed: %s\n' "$1" >&2
  exit 1
}

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT INT TERM

mkdir -p "$work/bin"
cat >"$work/bin/id" <<'EOF'
#!/bin/sh
echo 0
EOF
cat >"$work/bin/chown" <<'EOF'
#!/bin/sh
printf '%s\n' "$*" >>"$STUB_LOG"
EOF
cat >"$work/bin/su-exec" <<'EOF'
#!/bin/sh
exit 0
EOF
chmod +x "$work/bin/id" "$work/bin/chown" "$work/bin/su-exec"

# run_case <name> <create_spool:0|1>
run_case() {
  case_dir="$work/$1"
  mkdir -p "$case_dir/app"
  if [ "$2" = 1 ]; then
    mkdir "$case_dir/app/payload-spool"
  fi
  sed "s#/app/#$case_dir/app/#g" deploy/docker-entrypoint.sh >"$case_dir/entrypoint.sh"
  : >"$case_dir/chown.log"
  STUB_LOG="$case_dir/chown.log" PATH="$work/bin:$PATH" \
    sh "$case_dir/entrypoint.sh" /bin/true || fail "$1: entrypoint exited non-zero"
}

run_case mounted 1
grep -Fqx "sub2api:sub2api $work/mounted/app/payload-spool" "$work/mounted/chown.log" || \
  fail 'existing /app/payload-spool was not chowned to sub2api:sub2api'
grep -Fq -- "-R sub2api:sub2api $work/mounted/app/payload-spool" "$work/mounted/chown.log" && \
  fail '/app/payload-spool must not be chowned recursively'

run_case unmounted 0
[ ! -e "$work/unmounted/app/payload-spool" ] || \
  fail 'entrypoint must not create /app/payload-spool when it is not mounted'
grep -Fq "payload-spool" "$work/unmounted/chown.log" && \
  fail 'entrypoint chowned payload-spool although it does not exist'

printf 'docker entrypoint payload spool test passed\n'
