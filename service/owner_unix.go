// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !windows

package service

import (
	"os"
	"os/user"
	"strconv"
	"syscall"
)

// owner 返回文件所有者的用户名；所有者是 root 或无法读取时返回空。
func owner(path string) string {
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st.Uid == 0 {
		return ""
	}
	uid := strconv.FormatUint(uint64(st.Uid), 10)
	u, err := user.LookupId(uid)
	if err != nil {
		return uid // 例如来自目录服务的用户；绝不因此退回到 root
	}
	return u.Username
}

// Warning 指出一个可以运行但不够稳妥的安装方式。
func Warning(s Spec) string {
	if os.Getuid() == 0 && owner(s.Config) == "" {
		return "配置文件归 root 所有，因此服务以 root 身份运行。weft 不需要 root：把配置文件改为归普通用户所有，再重新安装"
	}
	return ""
}
