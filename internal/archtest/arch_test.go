// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package archtest 检查架构约束。
package archtest

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

const module = "github.com/congwa/weft"

func list(t *testing.T, args ...string) []string {
	t.Helper()
	cmd := exec.Command("go", append([]string{"list"}, args...)...)
	cmd.Dir = "../.."
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(out)), "\n")
}

func TestOnlyTransportUsesTsubasa(t *testing.T) {
	for _, line := range list(t, "-f", `{{.ImportPath}} {{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}}`, "./...") {
		f := strings.Fields(line)
		for _, imp := range f[1:] {
			if !strings.HasPrefix(imp, "github.com/AFK-in-RL/tsubasa") {
				continue
			}
			if f[0] != module+"/transport" {
				t.Errorf("%s 引用了 %s", f[0], imp)
			}
			if strings.Contains(imp, "/internal/") {
				t.Errorf("引用了 tsubasa 的内部包 %s", imp)
			}
		}
	}
}

func TestNoKernelModules(t *testing.T) {
	for _, m := range list(t, "-deps", "-f", `{{with .Module}}{{.Path}}{{end}}`, "./cmd/weft") {
		if strings.HasPrefix(m, "github.com/metacubex/") || strings.HasPrefix(m, "github.com/MetaCubeX/") ||
			strings.HasPrefix(m, "github.com/sagernet/sing") {
			t.Errorf("链接了内核模块 %s", m)
		}
	}
}

func TestNoticesShipped(t *testing.T) {
	for file, want := range map[string]string{
		"NOTICE":              "Required Notice: Copyright 2026 AFK-in-RL (https://github.com/AFK-in-RL)",
		"LICENSE":             "PolyForm Noncommercial License 1.0.0",
		"THIRD_PARTY_NOTICES": "github.com/AFK-in-RL/tsubasa v",
		"scripts/build.sh":    "cp -R README.md LICENSE NOTICE THIRD_PARTY_NOTICES",
	} {
		b, err := os.ReadFile("../../" + file)
		if err != nil || !strings.Contains(string(b), want) {
			t.Errorf("%s 缺少 %q %v", file, want, err)
		}
	}
}
