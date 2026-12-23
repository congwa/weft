// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/congwa/weft/runtime"
)

// detect 由版本输出判断内核类型以及是否内置了 weft，不依赖文件名。
func detect(ctx context.Context, binary string) (a runtime.Adapter, native bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// 顺序不能颠倒：mihomo 会忽略 version 参数，直接按默认配置启动；sing-box 遇到 -v 只会报错退出。
	if out, err := exec.CommandContext(ctx, binary, "-v").Output(); err == nil && strings.HasPrefix(string(out), "Mihomo") {
		a, err = adapter("mihomo")
		return a, builtIn(out), err
	}
	if out, err := exec.CommandContext(ctx, binary, "version").Output(); err == nil && strings.HasPrefix(string(out), "sing-box version") {
		a, err = adapter("sing-box")
		return a, builtIn(out), err
	}
	return nil, false, fmt.Errorf("%s 不是可识别的 mihomo 或 sing-box 程序", binary)
}

// builtIn 识别 scripts/build-kernel.sh 写入的版本后缀。
func builtIn(version []byte) bool {
	first, _, _ := strings.Cut(string(version), "\n")
	return strings.Contains(first, "-weft")
}
