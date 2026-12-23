// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package runtime_test

import (
	"encoding/json"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/congwa/weft/core/config"
	"github.com/congwa/weft/runtime"
	"github.com/congwa/weft/runtime/mihomo"
	"github.com/congwa/weft/runtime/singbox"
)

var client = config.Client{Listen: "127.0.0.1:17890", Token: `t"o:k#en`, Nodes: []config.Node{{Name: "东京 #1"}, {Name: "yes"}}}

func TestMihomo(t *testing.T) {
	b, err := mihomo.Adapter{}.Render(client, runtime.Options{Process: "weft.exe"})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Proxies []struct {
			Name, Type, Server, Username, Password string
			Port                                   int
			UDP                                    bool `yaml:"udp"`
		}
		Rules []string
	}
	if err := yaml.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	p := got.Proxies[0]
	if p.Name != "东京 #1" || p.Username != p.Name || p.Password != client.Token || p.Type != "socks5" || p.Port != 17890 || !p.UDP ||
		got.Proxies[1].Name != "yes" || got.Rules[0] != "PROCESS-NAME,weft.exe,DIRECT" {
		t.Fatalf("%s", b)
	}
	b, _ = mihomo.Adapter{}.Render(client, runtime.Options{ProxiesOnly: true})
	if strings.Contains(string(b), "rules") {
		t.Fatalf("%s", b)
	}
}

func TestSingBox(t *testing.T) {
	b, err := singbox.Adapter{}.Render(client, runtime.Options{Process: "weft"})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Outbounds []struct {
			Type, Tag, Server, Username, Password string
			ServerPort                            int `json:"server_port"`
		}
		Route struct {
			Rules []struct {
				ProcessName []string `json:"process_name"`
				Outbound    string
			}
		}
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	o := got.Outbounds
	if len(o) != 3 || o[0].Tag != "东京 #1" || o[0].Username != o[0].Tag || o[0].Password != client.Token || o[0].ServerPort != 17890 ||
		got.Route.Rules[0].Outbound != o[2].Tag || got.Route.Rules[0].ProcessName[0] != "weft" {
		t.Fatalf("%s", b)
	}
}

func TestReservedNames(t *testing.T) {
	for _, name := range []string{"DIRECT", "REJECT", "GLOBAL"} {
		c := client
		c.Nodes = []config.Node{{Name: name}}
		if _, err := (mihomo.Adapter{}).Render(c, runtime.Options{}); err == nil {
			t.Error(name, "应被拒绝")
		}
	}
}

func TestProcessNameFollowsBinary(t *testing.T) {
	name, err := runtime.ProcessName()
	if err != nil || !strings.HasPrefix(name, "runtime.test") {
		t.Fatal(name, err)
	}
}
