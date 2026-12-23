#!/usr/bin/env bash
# 下载官方 mihomo 与 sing-box 并校验 SHA-256，最后一行输出 WEFT_KERNELS 的值。
# 用法: scripts/kernels.sh <目录> <stable|preview>   需要 gh 与 jq
set -euo pipefail
dir=${1:?缺少目录} channel=${2:-stable}
os=$(uname -s | tr '[:upper:]' '[:lower:]') arch=$(uname -m)
case $arch in x86_64) arch=amd64 ;; aarch64) arch=arm64 ;; esac
mkdir -p "$dir"; dir=$(cd "$dir" && pwd)

# asset <仓库> <标签> <文件名正则>：输出「名称 摘要 地址」
asset() {
  gh api "repos/$1/releases/tags/$2" | jq -er --arg re "$3" \
    '[.assets[] | select(.name | test($re))][0] | [.name, (.digest | ltrimstr("sha256:")), .browser_download_url] | @tsv'
}
fetch() { # <子目录> <名称> <摘要> <地址>
  mkdir -p "$dir/$1"
  curl -sSfL --retry 3 -o "$dir/$1/$2" "$4"
  echo "$3  $dir/$1/$2" | shasum -a 256 -c - >&2
}
if [ "$channel" = stable ]; then
  m=$(gh api repos/MetaCubeX/mihomo/releases/latest --jq .tag_name)
  s=$(gh api repos/SagerNet/sing-box/releases/latest --jq .tag_name)
else
  m=Prerelease-Alpha
  s=$(gh api 'repos/SagerNet/sing-box/releases?per_page=30' --jq '[.[] | select(.prerelease)][0].tag_name')
fi
suffix=$arch; [ "$arch" = amd64 ] && suffix=amd64-compatible
read -r name sum url < <(asset MetaCubeX/mihomo "$m" "^mihomo-$os-$suffix-(v|alpha-)[0-9a-f.]+\\.gz\$")
fetch "mihomo-$channel" "$name" "$sum" "$url"
gunzip -c "$dir/mihomo-$channel/$name" > "$dir/mihomo-$channel/mihomo"
chmod +x "$dir/mihomo-$channel/mihomo"
read -r name sum url < <(asset SagerNet/sing-box "$s" "^sing-box-[^-]+(-(alpha|beta|rc)\\.[0-9]+)?-$os-$arch\\.tar\\.gz\$")
fetch "sing-box-$channel" "$name" "$sum" "$url"
tar -xzf "$dir/sing-box-$channel/$name" -C "$dir/sing-box-$channel" --strip-components 1
"$dir/mihomo-$channel/mihomo" -v >&2
"$dir/sing-box-$channel/sing-box" version >&2
echo "$dir/mihomo-$channel/mihomo:$dir/sing-box-$channel/sing-box"
