// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package service

import (
	"os/exec"
	"path/filepath"
	"testing"

	"os"
)

func TestPlistIsValid(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.plist")
	if err := os.WriteFile(p, []byte(Render(Spec{"client", "/a & b/weft", "/c <d>/client.yaml"})), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("plutil", "-lint", p).CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
}
