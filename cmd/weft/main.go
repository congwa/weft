// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Command weft 是出口与中转，也能在本机提供 SOCKS5，供没有内置 weft 的官方内核使用。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	goruntime "runtime"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/congwa/weft/control"
	"github.com/congwa/weft/core"
	"github.com/congwa/weft/core/config"
	"github.com/congwa/weft/internal/app"
	"github.com/congwa/weft/runtime"
	"github.com/congwa/weft/runtime/mihomo"
	"github.com/congwa/weft/runtime/singbox"
	"github.com/congwa/weft/service"
	"github.com/congwa/weft/transport"
	"github.com/congwa/weft/udpframe"
)

// version 在发布构建时由 -ldflags 设置。
var version = "dev"

var adapters = []runtime.Adapter{mihomo.Adapter{}, singbox.Adapter{}}

const usage = `用法: weft <命令> [参数]

运行
  client  -c client.yaml [-v]      运行客户端，在本机提供 SOCKS5
  server  -c server.yaml [-v]      运行出口
  relay   -c relay.yaml  [-v]      运行中转

配置
  export  mihomo|sing-box [-c client.yaml] [--native] [--provider] [-o 文件]
                                   输出内核配置片段；--native 用于内置了 weft 的内核，
                                   否则经 weft client 使用；--provider 只输出节点
  check   -c 文件 [--kernel 内核程序]
                                   校验配置；指定内核时用它校验生成的片段

管理
  status  [-c 文件] [--json]       查看运行状态
  reload  [-c 文件]                热重载节点（客户端）或用户（出口）
  service install|uninstall client|server|relay [-c 文件]
  version
`

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "weft:", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(out, usage)
		return errors.New("缺少命令")
	}
	switch name, rest := args[0], args[1:]; name {
	case "client", "server", "relay":
		return serve(name, rest)
	case "export":
		return export(rest, out)
	case "check":
		return check(rest, out)
	case "status":
		return status(rest, out)
	case "reload":
		return reload(rest, out)
	case "service":
		return manage(rest, out)
	case "version", "-version", "--version":
		fmt.Fprintf(out, "weft %s (%s/%s, %s)\n%s\nUDP 封装格式 %d\n",
			version, goruntime.GOOS, goruntime.GOARCH, goruntime.Version(), transport.Version(), udpframe.Version)
		return nil
	case "help", "-h", "-help", "--help":
		fmt.Fprint(out, usage)
		return nil
	default:
		return fmt.Errorf("未知命令 %q；运行 weft help 查看用法", name)
	}
}

// parse 允许位置参数出现在选项之前或之后，返回位置参数。
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.Usage = func() { fmt.Fprint(fs.Output(), usage) }
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if args = fs.Args(); len(args) == 0 {
			return pos, nil
		}
		pos, args = append(pos, args[0]), args[1:]
	}
}

func none(pos []string) error {
	if len(pos) > 0 {
		return fmt.Errorf("多余的参数 %q", pos[0])
	}
	return nil
}

func serve(role string, args []string) error {
	fs := flag.NewFlagSet(role, flag.ContinueOnError)
	path := fs.String("c", role+".yaml", "配置文件")
	verbose := fs.Bool("v", false, "输出详细日志")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := none(pos); err != nil {
		return err
	}
	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	out, err := service.Output(*path)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: level}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return service.Host(ctx, role, func(ctx context.Context) error {
		switch role {
		case "client":
			c, err := app.NewClient(*path, log)
			if err != nil {
				return err
			}
			onHangup(ctx, log, c.Reload)
			return c.Run(ctx)
		case "server":
			s, err := app.NewServer(*path, log)
			if err != nil {
				return err
			}
			onHangup(ctx, log, s.Reload)
			return s.Run(ctx)
		default:
			onHangup(ctx, log, func() (any, error) { return nil, errors.New("中转不支持热重载，请重启") })
			return app.RunRelay(ctx, *path, log)
		}
	})
}

// onHangup 收到 SIGHUP 时热重载。Windows 没有这个信号，使用 weft reload。
func onHangup(ctx context.Context, log *slog.Logger, reload func() (any, error)) {
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		defer signal.Stop(hup)
		for {
			select {
			case <-ctx.Done():
				return
			case <-hup:
				if _, err := reload(); err != nil {
					log.Error("热重载失败，继续使用原配置", "error", err)
				}
			}
		}
	}()
}

func adapter(name string) (runtime.Adapter, error) {
	for _, a := range adapters {
		if a.Name() == name {
			return a, nil
		}
	}
	return nil, fmt.Errorf("未知内核 %q，可用 mihomo 或 sing-box", name)
}

func export(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	path := fs.String("c", "client.yaml", "客户端配置文件")
	native := fs.Bool("native", false, "用于内置了 weft 的内核")
	provider := fs.Bool("provider", false, "只输出节点")
	file := fs.String("o", "", "写入文件，权限为仅本人可读写")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("请指定一个内核：mihomo 或 sing-box")
	}
	a, err := adapter(pos[0])
	if err != nil {
		return err
	}
	cfg, err := config.LoadClient(*path)
	if err != nil {
		return err
	}
	process, err := runtime.ProcessName()
	if err != nil {
		return err
	}
	b, err := a.Render(cfg, runtime.Options{Process: process, ProxiesOnly: *provider, Native: *native})
	if err != nil {
		return err
	}
	if *file != "" {
		if err := os.WriteFile(*file, b, 0o600); err != nil {
			return err
		}
		return os.Chmod(*file, 0o600) // 文件原已存在时同样收紧：其中含有令牌或节点密码
	}
	_, err = out.Write(b)
	return err
}

func check(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	path := fs.String("c", "client.yaml", "配置文件")
	kernel := fs.String("kernel", "", "mihomo 或 sing-box 程序的路径")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := none(pos); err != nil {
		return err
	}
	kind, err := config.Kind(*path)
	if err != nil {
		return err
	}
	var client config.Client
	switch kind {
	case "client":
		client, err = config.LoadClient(*path)
	case "server":
		_, err = config.LoadServer(*path)
	case "relay":
		_, err = config.LoadRelay(*path)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s: %s 配置有效\n", *path, kind)
	if *kernel == "" {
		return nil
	}
	if kind != "client" {
		return errors.New("--kernel 只适用于客户端配置")
	}
	ctx := context.Background()
	a, native, err := detect(ctx, *kernel)
	if err != nil {
		return err
	}
	process, err := runtime.ProcessName()
	if err != nil {
		return err
	}
	if err := a.Check(ctx, *kernel, client, runtime.Options{Process: process, Native: native}); err != nil {
		return err
	}
	kindOf := "官方内核，经 weft client 使用"
	if native {
		kindOf = "内置了 weft"
	}
	fmt.Fprintf(out, "%s（%s）接受生成的片段\n", a.Name(), kindOf)
	return nil
}

func status(args []string, out io.Writer) error {
	b, asJSON, err := call("status", "GET", args)
	if err != nil {
		return err
	}
	if asJSON {
		_, err = out.Write(b)
		return err
	}
	var s struct {
		Role         string                `json:"role"`
		Listen       string                `json:"listen"`
		Nodes        []core.Status         `json:"nodes"`
		Associations int                   `json:"udp_associations"`
		Users        []transport.UserStats `json:"users"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	defer w.Flush()
	if s.Role == "server" {
		fmt.Fprintf(w, "UDP 关联: %d\n用户\t会话\t连接\t上行\t下行\n", s.Associations)
		for _, u := range s.Users {
			if u.Name == "" {
				u.Name = "（中转链路）" // 承载会话的外层，不属于某个用户
			}
			fmt.Fprintf(w, "%s\t%d\t%d\t%s\t%s\n", u.Name, u.Sessions, u.Flows, size(u.Up), size(u.Down))
		}
		return nil
	}
	fmt.Fprintf(w, "监听: %s\n节点\t状态\t入口\tTCP\tUDP\t路径（* 为正在使用）\n", s.Listen)
	for _, n := range s.Nodes {
		entry, paths := "-", n.Error
		if n.Stats != nil {
			entry, paths = n.Stats.Entry, describe(n.Stats.Paths)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d\t%s\n", n.Name, n.State, entry, n.Connections, n.Associations, paths)
	}
	return nil
}

func describe(paths []transport.Path) string {
	var out []string
	for _, p := range paths {
		s := fmt.Sprintf("%v 丢包 %.1f%%", p.RTT.Round(100*time.Microsecond), 100*max(p.Loss, p.LossIn))
		if p.Dead {
			s = "无应答"
		}
		if p.Active {
			s += "*"
		}
		out = append(out, s)
	}
	return strings.Join(out, " | ")
}

func size(n uint64) string {
	f, unit := float64(n), "B"
	for _, u := range []string{"KiB", "MiB", "GiB", "TiB"} {
		if f < 1024 {
			break
		}
		f, unit = f/1024, u
	}
	return fmt.Sprintf("%.1f %s", f, unit)
}

func reload(args []string, out io.Writer) error {
	b, _, err := call("reload", "POST", args)
	if err != nil {
		return err
	}
	_, err = out.Write(b)
	return err
}

func call(op, method string, args []string) (b []byte, asJSON bool, err error) {
	fs := flag.NewFlagSet(op, flag.ContinueOnError)
	path := fs.String("c", "client.yaml", "运行中的 weft 使用的配置文件")
	fs.BoolVar(&asJSON, "json", false, "输出 JSON")
	pos, err := parse(fs, args)
	if err != nil {
		return nil, false, err
	}
	if err := none(pos); err != nil {
		return nil, false, err
	}
	sock, err := control.Path(*path)
	if err != nil {
		return nil, false, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	b, err = control.Call(ctx, sock, method, op)
	return b, asJSON, err
}

func manage(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("service", flag.ContinueOnError)
	path := fs.String("c", "", "配置文件")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 || (pos[1] != "client" && pos[1] != "server" && pos[1] != "relay") {
		return errors.New("用法: weft service install|uninstall client|server|relay [-c 文件]")
	}
	role := pos[1]
	switch pos[0] {
	case "install":
		if *path == "" {
			*path = role + ".yaml"
		}
		if err := check([]string{"-c", *path}, io.Discard); err != nil {
			return err // 不安装一个注定启动失败的服务
		}
		spec, err := service.NewSpec(role, *path)
		if err != nil {
			return err
		}
		where, err := service.Install(spec)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "已安装并启动: %s\n", where)
		if warning := service.Warning(spec); warning != "" {
			fmt.Fprintln(out, "注意:", warning)
		}
		return nil
	case "uninstall":
		if err := service.Uninstall(role); err != nil {
			return err
		}
		fmt.Fprintln(out, "已卸载")
		return nil
	}
	return fmt.Errorf("未知操作 %q", pos[0])
}
