#!/usr/bin/env bash
# 预构建和标签回退使用相同的 Linux amd64 输入、Go 参数和 Dockerfile。
set -euo pipefail

test "$(git rev-parse HEAD)" = "$TARGET_SHA"
test -s backend/internal/web/dist/index.html
want="go$(awk '$1 == "go" {print $2}' backend/go.mod)"
test "$(go env GOVERSION)" = "$want"
context=$(mktemp -d "$RUNNER_TEMP/linky-build.XXXXXXXX")
trap 'rm -rf -- "$context"' EXIT
mkdir -p "$context/backend" "$context/deploy"
cp -R backend/resources "$context/backend/"
cp deploy/docker-entrypoint.sh "$context/deploy/"
cp Dockerfile.goreleaser "$context/Dockerfile"
printf '%s\n' "$VERSION" > backend/cmd/server/VERSION
# 同一提交重建时固定编译日期，避免重试仅因当前时间而改变版本信息。
built=$(git show -s --format=%cI HEAD)
go mod tidy -C backend
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -C backend -tags=embed \
  -ldflags "-s -w -X main.Commit=$TARGET_SHA -X main.Date=$built -X main.BuildType=release" \
  -o "$context/sub2api" ./cmd/server

docker buildx build --platform linux/amd64 --provenance=false --sbom=false \
  --label "org.opencontainers.image.version=$VERSION" \
  --label "org.opencontainers.image.revision=$TARGET_SHA" \
  --label "org.opencontainers.image.source=https://github.com/$GITHUB_REPOSITORY" \
  --output "type=oci,dest=$RUNNER_TEMP/image.tar" "$context"
