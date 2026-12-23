// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package service

import (
	"strings"
	"testing"
)

func TestUnit(t *testing.T) {
	for role, reload := range map[string]bool{"server": true, "relay": false} {
		u := Render(Spec{role, "/a b/weft", "/c%d/" + role + ".yaml"})
		if strings.Contains(u, "ExecReload") != reload || !strings.Contains(u, `ExecStart="/a b/weft" `+role+` -c "/c%%d/`+role+`.yaml"`) || strings.Contains(u, "%!") {
			t.Errorf("%s:\n%s", role, u)
		}
	}
}
