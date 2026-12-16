#!/usr/bin/env bash
set -euo pipefail
cd "$RUNNER_TEMP"
curl --fail --silent --show-error --location --retry 3 \
  https://github.com/regclient/regclient/releases/download/v0.12.0/regctl-linux-amd64 -o regctl
echo '5d29de7d03b04b50e03d7504bf57430d0d0cb434ffa126989b09960f1b0180e4  regctl' | sha256sum --check
mkdir -p linky-bin
chmod +x regctl
mv regctl linky-bin/
echo "$RUNNER_TEMP/linky-bin" >> "$GITHUB_PATH"
