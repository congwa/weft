#!/usr/bin/env bash
# 把 weft 内置进官方内核并编译。产物只供自己使用，不能对外发布（见 README 的许可证一节）。
# 用法: scripts/build-kernel.sh <mihomo|sing-box> [版本标签] [输出文件]
# 版本默认取 kernels/versions；交叉编译时设置 GOOS、GOARCH（以及 GOARM、GOMIPS 等）。
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
name=${1:?缺少内核名称} tag=${2:-}
[ -n "$tag" ] || tag=$(awk -v n="$name" '$1 == n { print $2 }' "$root/kernels/versions")
case $name in
  mihomo) repo=https://github.com/MetaCubeX/mihomo.git ;;
  sing-box) repo=https://github.com/SagerNet/sing-box.git ;;
  *) echo "未知内核 $name：只支持 mihomo 与 sing-box" >&2; exit 1 ;;
esac
goos=$(go env GOOS) goarch=$(go env GOARCH) ext=
[ "$goos" = windows ] && ext=.exe
out=${3:-$root/build/$name-weft-$goos-$goarch$ext}
mkdir -p "$(dirname "$out")"; out=$(cd "$(dirname "$out")" && pwd)/$(basename "$out")
src=$(mktemp -d); trap 'chmod -R u+w "$src"; rm -rf "$src"' EXIT
git -c advice.detachedHead=false clone -q --depth 1 -b "$tag" "$repo" "$src/k"
cd "$src/k"

# insert <文件> <锚点行>：把标准输入插到锚点之后。锚点必须恰好出现一次，否则说明上游结构变了。
insert() {
  local n; n=$(grep -cxF "$2" "$1" || true)
  [ "$n" = 1 ] || { echo "$name $tag 的 $1 中，锚点「$2」出现 $n 次；请更新 scripts/build-kernel.sh" >&2; exit 1; }
  cat > "$src/new"
  awk -v anchor="$2" -v new="$src/new" '{ print } $0 == anchor { while ((getline l < new) > 0) print l }' "$1" > "$src/out"
  cat "$src/out" > "$1"
}
cp -R "$root/kernels/$name/." .
upstream=$(awk '$1 == "go" { print $2 }' go.mod)
if [ "$name" = mihomo ]; then
  insert adapter/parser.go $'\tswitch proxyType {' <<'E'
	case "weft":
		proxy, err = outbound.ParseWeft(decoder, mapping, basicOption)
E
  insert constant/adapters.go $'\tswitch at {' <<'E'
	case Weft:
		return "Weft"
E
  main=. tags=with_gvisor pkg=github.com/metacubex/mihomo/constant flags=
else
  insert include/registry.go $'\tregistry := outbound.NewRegistry()' <<<$'\tregisterWeftOutbound(registry)'
  main=./cmd/sing-box tags=$(cat release/DEFAULT_BUILD_TAGS_OTHERS) pkg=github.com/sagernet/sing-box/constant flags=$(cat release/LDFLAGS)
fi
go mod edit -require=github.com/congwa/weft@v0.0.0 -replace="github.com/congwa/weft=$root"
# 依赖中的 replace 不会传递，需要在主模块里重复声明。
go mod edit -replace="github.com/AFK-in-RL/tsubasa=$root/third_party/tsubasa"
# weft 要求较新的 Go；用 godebug 保留内核原本声明的运行时行为。
go mod edit -godebug="default=go$(cut -d. -f1,2 <<<"$upstream")"
CGO_ENABLED=0 GOFLAGS=-mod=mod go build -trimpath -tags "$tags" -o "$out" \
  -ldflags "-X '$pkg.Version=${tag#v}-weft' $flags -s -w -buildid=" "$main"
echo "$out"
