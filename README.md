# weft

**weft 是抗丢包、多路径的代理传输，让 mihomo 和 sing-box 在丢包线路上跑得快、不断线。** 基于 [tsubasa](https://github.com/AFK-in-RL/tsubasa)，双内核共用一份核心代码。

相比 VLESS（TCP / TLS / Reality）和 Hysteria 2（hy2），使用 weft 获得：

| 获得 | VLESS | Hysteria 2 | weft |
| :--- | :--- | :--- | :--- |
| **丢包免重传、近满速** | TCP 丢包降速重传 | Brutal 强发仍等重传，需填带宽 | FEC 原地补包 + 自动测速，免等重传 |
| **多路径自动择优** | 单连接绑死一条路 | 单会话只走一条路 | 默认 4 路 + 原生多端口，自动绕开烂路 |
| **抗丢包真 UDP** | TCP 封装，易队头阻塞 | 直发不补包，丢包即丢 | 独立通道 + FEC/HARQ + 全锥形 NAT |
| **切入口换端口不断线** | 换端口或切网即断连 | 跳端口常需 iptables，无多入口无缝切 | 原生多端口跳变、多入口切换、切 TUN 保活 |
| **中转抗丢包且零信任** | 逐跳叠加丢包，或暴露给中转 | 无原生零信任多跳中转 | 每跳独立纠错，用户流量端到端加密 |
| **自动避开包长黑洞** | TCP 不受 UDP 限长影响 | 无包长黑洞规避 | 自动探测丢包区间，内部填充或拆分绕过 |
| **密码即用、抗量子** | 需证书或 Reality 参数 | 需域名或自签 TLS 证书 | 仅凭密码部署，默认 X25519 + ML-KEM-768 |

**伪装技术对比：**

| 方案 | 伪装形态 | 陌生探测 | 区别与取舍 |
| :--- | :--- | :--- | :--- |
| **VLESS TLS / Reality** | TCP 完整 TLS 1.3 | 自建回落或借用真实 HTTPS 站 | 握手最完整，适合封 UDP 或严检 TLS |
| **Hysteria 2** | 完整 HTTP/3，或 Salamander 随机 UDP | 回落伪装站，或静默丢弃 | QUIC 握手完整但需 TLS 证书；Brutal 强发有节奏特征 |
| **weft 默认混淆** | 无固定字节随机 UDP | 静默丢弃，无回应 | 零协议特征、抗限包长，但不模仿具体协议 |
| **weft `look: quic`** | HTTP/3 首包 + QUIC 短包头 | 静默丢弃，或回落真实 HTTP/3 站 | 免证书借真站，但只模仿首包与包头，需过 1250B 包 |

仅适用于 UDP 可达线路，无 TCP 回退，不支持 iOS / Android；封 UDP 或需完整 TLS 伪装时，由内核切 VLESS 兜底。

> **仅限非商业用途。** 本项目源码公开，但不是开源软件，采用 [PolyForm Noncommercial 1.0.0](LICENSE)，因为它包含同样许可证的 tsubasa。

## 两种接入方式

```text
内置   应用 ─► mihomo / sing-box（含 weft） ═════ 加密 UDP ═► weft server ─► 目标
独立   应用 ─► 官方 mihomo / sing-box ─► weft client ═ 加密 UDP ═► weft server ─► 目标
```

| 接入方式 | 内核 | 特点 |
| :--- | :--- | :--- |
| **内置**（推荐） | 用脚本自己编译 | 少一次本机转发，客户端 CPU 省约三成；只有一个进程；可放进订阅 |
| 独立 | 官方原版 | 不用编译，升级内核直接换文件；要多运行一个 `weft client` |

两种方式使用同一套服务器和节点参数，可以随时互换。

## 部署出口

需要一台能放行 UDP 的服务器。不需要 root、TUN 或 iptables。

1. 复制 [examples/server.yaml](examples/server.yaml) 为 `server.yaml`，**改掉其中的密码**，然后收紧权限：

   ```bash
   chmod 600 server.yaml
   ```

2. 在防火墙放行 `listen` 与 `carry_listen` 的 UDP 端口。
3. 启动：

   ```bash
   weft server -c server.yaml
   ```

## 接入方式一：内置进内核

1. 编译。需要 git 和 [mise](https://mise.jdx.dev)，在本仓库目录内运行：

   ```bash
   mise exec -- scripts/build-kernel.sh mihomo
   ```

   ```bash
   mise exec -- scripts/build-kernel.sh sing-box
   ```

   脚本取官方源码，加入适配器后编译到 `build/`。给其他设备编译时在前面加 `GOOS`、`GOARCH`，例如软路由用 `GOOS=linux GOARCH=arm64`。
2. 用编出的程序替换原来的内核。使用 Clash 类图形客户端时，替换它的内核文件，并重新授予虚拟网卡权限。
3. 在内核配置里添加节点。

mihomo：

```yaml
proxies:
  - { name: tokyo, type: weft, user: alice, password: "...", entries: ["tokyo.example.com:15300-15307"] }
```

sing-box，入口是域名时要像其他出站一样设置 `domain_resolver`：

```json
{ "type": "weft", "tag": "tokyo", "user": "alice", "password": "...", "entries": ["tokyo.example.com:15300-15307"] }
```

其余参数与 [examples/client.yaml](examples/client.yaml) 的节点相同：`paths`、`hop`、`always-on`、`chain-password`、`look`、`look-name`。sing-box 用下划线，如 `always_on`。已有 `client.yaml` 时可以直接生成：

```bash
weft export mihomo --native -c client.yaml
```

网卡绑定、路由标记和 DNS 都沿用内核自己的设置，不需要进程直连规则。mihomo 重载配置或刷新订阅时，没有改动的节点不断线。不支持 `dialer-proxy` 与 `detour`，经过中转请用下面的多入口方式。

> 编出的内核**只能自己使用，不能发给别人**：它同时含有 GPLv3 与非商业许可证的代码。

## 接入方式二：独立客户端加官方内核

1. 复制 [examples/client.yaml](examples/client.yaml) 为 `client.yaml`，填写服务器地址和密码，权限同样设为 600。
2. 启动。首次启动会生成本机令牌，保存在 `client.token`，防止其他本机程序借用端口。

   ```bash
   weft client -c client.yaml
   ```

3. 生成内核配置片段，合并进你的配置。`weft` 不改写你的内核配置。

   ```bash
   weft export mihomo -c client.yaml
   ```

   ```bash
   weft export sing-box -c client.yaml
   ```

**直连规则必须放在规则列表最前面**，它防止 `weft` 自己的流量被 TUN 抓回。mihomo 的节点名不能用 `DIRECT`、`REJECT` 等保留名称。加 `--provider -o 文件` 只输出节点，可作为 mihomo `proxy-providers` 的本地文件；该文件须在 mihomo 主目录内，或加入 `SAFE_PATHS`。

## 多入口与中转

节点填写 `chain_password` 后可以有多个 `entries`，每个入口是出口的 `carry_listen`，或一台中转（[examples/relay.yaml](examples/relay.yaml)）。当前入口失效时自动切到下一个，已有连接不断开。中转看不到流量内容，也不能冒充出口。

换**出口**必然断开已有连接，请用内核的 `fallback` 或 `url-test` 组在节点之间切换。

## 端口跳变与常驻

| 节点选项 | 默认 | 作用 |
| :--- | :--- | :--- |
| `hop` | `20m` | 约每隔这么久（上下浮动三成）换一组本机源端口并重新握手，避免单条 UDP 流持续数天。已有连接不断开。最短 `1m`，`off` 表示不换。服务器端口平时不变，被封锁时才换到监听范围内的下一个 |
| `always_on` | `false` | 启动即连接，空闲时不释放，断线后一直重试。首次使用不再等待握手，代价是每个节点常驻内存并持续发送保活包，建议只给常用节点开启 |

默认情况下，节点在首次使用时连接，空闲 5 分钟后释放。`relay.yaml` 也可以填写 `hop`，管中转到出口的一段。

## 常用操作

| 操作 | 命令 |
| :--- | :--- |
| 修改节点或用户后热重载 | `weft reload -c <配置>` |
| 用官方内核校验片段 | `weft check -c client.yaml --kernel <内核程序>` |
| 安装为系统服务 | `weft service install client -c client.yaml` |
| 卸载系统服务 | `weft service uninstall client` |

热重载不影响未改动的节点和用户；监听地址等其他设置需要重启。中转不支持热重载，但出口的域名换了地址时会自动跟随。升级步骤见 [docs/upgrade.md](docs/upgrade.md)。

## 连不上时

出口不回应任何认不出的握手，所以下面几种情况的表现都是“无应答”：

- 用户密码或 `chain_password` 不一致。
- 两端时钟相差超过 120 秒。
- UDP 端口没有放行，或所在网络封锁 UDP。
- 两端的 tsubasa 代际不同，见 `weft version`。

## 须知

- tsubasa 的握手**没有经过外部密码学审计**。
- 目标不可达时，应用看到的是连接后被重置，而不是连接失败。
- 出口默认拒绝访问回环、内网、云平台元数据地址，以及**出口服务器自身的公网地址**。经由自身地址连接会绕过外部防火墙。要经代理访问这台服务器上的网站或 SSH，把它的公网 IP 加入 `allow_private`；拒绝时出口日志会提示。
- 没有 TCP 回退。UDP 被完全封锁时，请让内核切到其他类型的节点。
- 不支持 iOS 和 Android。

## 开发

Go 由 [mise](https://mise.jdx.dev) 管理：

```bash
mise trust && mise install
```

```bash
mise exec -- go test -race ./...
```

| 检查 | 方法 |
| :--- | :--- |
| 内置内核端到端 | `WEFT_NATIVE_KERNELS=<mihomo>:<sing-box>` 加 `go test -run "Native\|TestLook" ./internal/app` |
| 官方内核端到端 | `WEFT_KERNELS=<mihomo>:<sing-box>` 加 `go test -run TestOfficialKernels ./internal/app` |
| 吞吐，100 Mbit/s、120 毫秒 | 再加 `WEFT_PERF_LOSS=5` 与 `-run TestThroughput` |
| 随机断开 1000 次，连接空闲 150 秒 | `WEFT_LONG=1` 与 `-run "TestFlapping\|TestIdleStreamSurvives"` |
| TUN 回环，Linux | `sudo scripts/tun-test.sh <weft> <内核>` |

只有 `transport` 目录可以引用 tsubasa，由 `internal/archtest` 检查。

`third_party/tsubasa` 是官方版本加上 [third_party/tsubasa.patch](third_party/tsubasa.patch)：Linux 上合并接收数据报（UDP_GRO）、两端都支持时改用 AES-128-GCM、收发时复用缓冲区。改动后运行 `scripts/tsubasa.sh diff` 更新补丁。

## 许可证

[PolyForm Noncommercial 1.0.0](LICENSE)，声明见 [NOTICE](NOTICE) 与 [THIRD_PARTY_NOTICES](THIRD_PARTY_NOTICES)。`kernels/` 中的适配器为 GPL-3.0-or-later。本项目与 mihomo、sing-box 没有关联，也不分发它们，包括内置了 weft 的版本。
