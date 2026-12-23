#!/usr/bin/env bash
# 在两个 Linux 网络命名空间中验证：内核开启 TUN、且没有进程直连规则时，weft 不产生流量回环。
# 官方内核经 weft client 使用；由 build-kernel.sh 编译的内核直接使用内置节点。
# 不影响宿主机网络。用法: sudo scripts/tun-test.sh <weft 程序> <内核程序>
set -euo pipefail
weft=$(realpath "$1") kernel=$(realpath "$2")
[ "$(uname -s)" = Linux ] && [ "$(id -u)" = 0 ] || { echo "需要 Linux 与 root" >&2; exit 1; }
c=weft-c-$$ e=weft-e-$$ target=203.0.113.10
dir=$(mktemp -d); pids=()
cleanup() {
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  wait 2>/dev/null || true
  ip netns del "$c" 2>/dev/null || true
  ip netns del "$e" 2>/dev/null || true
  rm -rf "$dir"
}
trap cleanup EXIT
ip netns add "$c"; ip netns add "$e"
ip -n "$c" link add veth0 type veth peer name veth0 netns "$e"
ip -n "$c" addr add 10.99.0.2/24 dev veth0; ip -n "$e" addr add 10.99.0.1/24 dev veth0
for n in "$c" "$e"; do ip -n "$n" link set lo up; ip -n "$n" link set veth0 up; done
ip -n "$c" route add default via 10.99.0.1
ip -n "$e" addr add "$target/32" dev lo

mkdir "$dir/www"; head -c 20000000 /dev/urandom > "$dir/www/data"
ip netns exec "$e" python3 -m http.server 80 --bind "$target" --directory "$dir/www" 2> "$dir/http.log" & pids+=($!)
cat > "$dir/echo.py" <<'P'
import socket
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.bind(("203.0.113.10", 5353))
while True:
    b, a = s.recvfrom(65535); s.sendto(a[0].encode() + b"|" + b, a)
P
ip netns exec "$e" python3 "$dir/echo.py" & pids+=($!)
umask 077
cat > "$dir/server.yaml" <<Y
listen: ":15300"
users: [{ name: a, password: password-a }]
Y
cat > "$dir/client.yaml" <<Y
token: tun-test-token
nodes: [{ name: node, user: a, password: password-a, entries: ["10.99.0.1:15300"] }]
Y
ip netns exec "$e" "$weft" server -c "$dir/server.yaml" & pids+=($!)
# 先用 -v 判断：mihomo 会忽略 version 参数并直接启动。
if version=$("$kernel" -v 2>/dev/null) && [[ $version == Mihomo* ]]; then kind=mihomo; else kind=sing-box version=$("$kernel" version); fi
if [[ ${version%%$'\n'*} == *-weft* ]]; then
  json='"type": "weft", "tag": "node", "user": "a", "password": "password-a", "entries": ["10.99.0.1:15300"]'
  yaml='name: node, type: weft, user: a, password: password-a, entries: ["10.99.0.1:15300"]'
else
  json='"type": "socks", "tag": "node", "server": "127.0.0.1", "server_port": 17890, "username": "node", "password": "tun-test-token"'
  yaml='name: node, type: socks5, server: 127.0.0.1, port: 17890, username: node, password: tun-test-token, udp: true'
  ip netns exec "$c" "$weft" client -c "$dir/client.yaml" & pids+=($!)
fi
if [ "$kind" = sing-box ]; then
  cat > "$dir/k.json" <<J
{ "log": { "level": "warn" },
  "inbounds": [{ "type": "tun", "tag": "tun", "address": ["172.19.0.1/30"], "auto_route": true, "strict_route": true }],
  "outbounds": [{ $json }],
  "route": { "auto_detect_interface": true, "final": "node" } }
J
  ip netns exec "$c" "$kernel" run -D "$dir" -c "$dir/k.json" & pids+=($!)
else
  cat > "$dir/k.yaml" <<Y
mode: rule
log-level: warning
tun: { enable: true, stack: gvisor, auto-route: true, auto-detect-interface: true }
proxies: [{ $yaml }]
rules: ["MATCH,node"]
Y
  ip netns exec "$c" "$kernel" -d "$dir" -f "$dir/k.yaml" & pids+=($!)
fi
for _ in $(seq 50); do
  ip netns exec "$c" ip route get "$target" 2>/dev/null | grep -qv 'dev veth0' && break
  sleep 0.2
done
sleep 1
echo "TCP"; ip netns exec "$c" curl -sSf -m 30 --retry 3 --retry-all-errors -o "$dir/got" "http://$target/data"
cmp "$dir/got" "$dir/www/data"
if grep -q '^10\.99\.0\.2 ' "$dir/http.log"; then echo "失败：流量没有经过隧道" >&2; exit 1; fi
echo "UDP"; ip netns exec "$c" python3 - <<'P'
import socket
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.settimeout(1)
for _ in range(10):
    s.sendto(b"ping", ("203.0.113.10", 5353))
    try: b = s.recv(1000)
    except TimeoutError: continue
    src, _, data = b.partition(b"|")
    assert data == b"ping" and src != b"10.99.0.2", b
    break
else: raise SystemExit("没有收到回包")
P
tx() { ip netns exec "$c" cat /sys/class/net/veth0/statistics/tx_packets; }
a=$(tx); sleep 5; b=$(tx)
echo "空闲 5 秒发出 $((b - a)) 个包"
[ $((b - a)) -lt 2000 ] || { echo "失败：疑似流量回环" >&2; exit 1; }
echo "通过"
