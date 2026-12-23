#!/usr/bin/env bash
# 构建发布产物到 dist/。用法: scripts/build.sh v1.2.3
set -euo pipefail
cd "$(dirname "$0")/.."
version=${1:?用法: scripts/build.sh <版本>}
if ! diff -q <(scripts/notices.sh) THIRD_PARTY_NOTICES >/dev/null; then
  echo "THIRD_PARTY_NOTICES 已过期，请运行 scripts/notices.sh > THIRD_PARTY_NOTICES" >&2; exit 1
fi
mkdir -p dist
tsubasa=$(go list -m -f '{{.Version}}' github.com/AFK-in-RL/tsubasa) # v1.310.29 对应上游的 310.29
stamp="-X main.version=$version -X github.com/AFK-in-RL/tsubasa/version.Version=${tsubasa#v1.}"
if [ -n "$(ls -A dist)" ]; then echo "dist/ 不为空，请先清空" >&2; exit 1; fi
for target in darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64; do
  os=${target%/*} arch=${target#*/} exe=weft
  [ "$os" = windows ] && exe=weft.exe
  name=weft-$version-$os-$arch
  mkdir "dist/$name"
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "-s -w $stamp" -o "dist/$name/$exe" ./cmd/weft
  cp -R README.md LICENSE NOTICE THIRD_PARTY_NOTICES examples "dist/$name/"
  go version -m "dist/$name/$exe" | sed "s|dist/$name/||" > "dist/$name/dependencies.txt"
  tar -C dist -czf "dist/$name.tar.gz" "$name"
  rm -r "dist/$name"
done
(cd dist && shasum -a 256 ./*.tar.gz | sed 's|\./||' > SHA256SUMS && cat SHA256SUMS)
