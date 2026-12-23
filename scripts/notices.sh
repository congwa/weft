#!/usr/bin/env bash
# 由实际链接的模块生成 THIRD_PARTY_NOTICES。用法: scripts/notices.sh > THIRD_PARTY_NOTICES
set -euo pipefail
cd "$(dirname "$0")/.."
export LC_ALL=C
mods=$(for os in linux darwin windows; do
  GOOS=$os go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}{{end}}{{end}}' ./cmd/weft
done | sort -u)
echo "weft 发布的程序包含以下第三方软件。"
for m in $mods; do
  dir=$(go list -m -f '{{.Dir}}' "$m")
  printf '\n%s\n%s %s\n%s\n' "$(printf '=%.0s' {1..78})" "$m" "$(go list -m -f '{{.Version}}' "$m")" "$(printf '=%.0s' {1..78})"
  for f in LICENSE NOTICE PATENTS; do
    if [ -f "$dir/$f" ]; then printf '\n--- %s ---\n\n' "$f"; cat "$dir/$f"; fi
  done
done
printf '\n%s\nGo %s 标准库与运行时\n%s\n\n' "$(printf '=%.0s' {1..78})" "$(go env GOVERSION)" "$(printf '=%.0s' {1..78})"
cat "$(go env GOROOT)/LICENSE"
