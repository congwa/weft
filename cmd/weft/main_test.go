// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const clientYAML = `nodes: [{ name: "a,b", user: u, password: "password1", entries: ["h.example:1"] }]`

func TestExportAndCheck(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "client.yaml")
	if err := os.WriteFile(cfg, []byte(clientYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for _, args := range [][]string{
		{"export", "mihomo", "-c", cfg, "--provider"}, {"export", "-c", cfg, "sing-box"}, {"export", "mihomo", "--native", "-c", cfg}, {"check", "-c", cfg}, {"version"},
	} {
		if err := run(args, &out); err != nil {
			t.Error(args, err)
		}
	}
	for _, args := range [][]string{{}, {"nope"}, {"export", "clash", "-c", cfg}, {"check", "-c", cfg, "extra"}, {"status", "-c", cfg}, {"service", "install", "x"}} {
		if err := run(args, &out); err == nil {
			t.Error(args, "应报错")
		}
	}
}

// TestCheckKernels 同时防止探测时误把内核启动起来。
func TestCheckKernels(t *testing.T) {
	native := filepath.SplitList(os.Getenv("WEFT_NATIVE_KERNELS"))
	bins := append(filepath.SplitList(os.Getenv("WEFT_KERNELS")), native...)
	if len(bins) == 0 {
		t.Skip("未设置 WEFT_KERNELS 与 WEFT_NATIVE_KERNELS")
	}
	cfg := filepath.Join(t.TempDir(), "client.yaml")
	if err := os.WriteFile(cfg, []byte(clientYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, bin := range bins {
		var out strings.Builder
		start := time.Now()
		if err := run([]string{"check", "-c", cfg, "--kernel", bin}, &out); err != nil || time.Since(start) > 8*time.Second {
			t.Error(bin, err, time.Since(start))
		}
		if strings.Contains(out.String(), "内置了 weft") != slices.Contains(native, bin) {
			t.Error("没有正确识别接入方式")
		}
		t.Log(strings.TrimSpace(out.String()))
	}
}
