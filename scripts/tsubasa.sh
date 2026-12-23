#!/usr/bin/env bash
# third_party/tsubasa = go.mod 中声明的 tsubasa 官方版本 + third_party/tsubasa.patch。
# 用法: scripts/tsubasa.sh check           核对两者一致
#       scripts/tsubasa.sh diff            用当前源码重新生成补丁（改动 third_party/tsubasa 之后）
#       scripts/tsubasa.sh update <版本>   换成官方新版本并重新应用补丁（需要工作区已提交，便于还原）
set -euo pipefail
cd "$(dirname "$0")/.."
module=github.com/AFK-in-RL/tsubasa
fetch() { # <版本> <目标目录>：由 go 按 go.sum 或校验数据库核对内容
  local dir; dir=$(cd / && GOFLAGS=-mod=mod go mod download -json "$module@$1" | awk -F'"' '$2 == "Dir" { print $4 }')
  [ -d "$dir" ] || { echo "取不到 $module@$1" >&2; exit 1; }
  mkdir -p "$2" && cp -R "$dir/." "$2" && chmod -R u+w "$2"
}
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
version=$(go list -m -f '{{.Version}}' "$module")
case ${1:-} in
  check|diff)
    fetch "$version" "$tmp/a"; cp -R third_party/tsubasa "$tmp/b"
    (cd "$tmp" && git -c core.autocrlf=false diff --no-index --no-color --no-ext-diff --no-prefix a b || true) > "$tmp/patch"
    if [ "$1" = diff ]; then cp "$tmp/patch" third_party/tsubasa.patch; exit; fi
    cmp "$tmp/patch" third_party/tsubasa.patch || { echo "third_party/tsubasa 与 $version 加补丁不一致；改动后请运行 scripts/tsubasa.sh diff" >&2; exit 1; }
    echo "third_party/tsubasa = $version + third_party/tsubasa.patch" ;;
  update)
    new=${2:?缺少版本}
    [ -z "$(git status --porcelain third_party/tsubasa)" ] || { echo "third_party/tsubasa 有未提交的改动" >&2; exit 1; }
    fetch "$new" "$tmp/src"
    (cd "$tmp/src" && git apply "$OLDPWD/third_party/tsubasa.patch") || { echo "补丁不能直接应用于 $new，需要人工合并；当前源码未改动" >&2; exit 1; }
    rm -rf third_party/tsubasa && cp -R "$tmp/src" third_party/tsubasa
    go mod edit -require="$module@$new" && go mod tidy && "$0" diff ;;
  *) sed -n '2,5p' "$0" >&2; exit 1 ;;
esac
