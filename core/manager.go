// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package core

import (
	"slices"
	"sync"

	"github.com/congwa/weft/core/config"
)

// ReloadReport 说明一次热重载做了什么。
type ReloadReport struct {
	Added, Changed, Removed, Kept []string
}

// Manager 按名称管理全部节点。
type Manager struct {
	connect Connector
	timing  Timing

	reload sync.Mutex // 串行化热重载
	mu     sync.RWMutex
	order  []string
	nodes  map[string]*Node
}

// NewManager 建立空的管理器，用 Reload 载入节点。
func NewManager(connect Connector, t Timing) *Manager {
	return &Manager{connect: connect, timing: t, nodes: make(map[string]*Node)}
}

// Node 返回指定名称的节点。
func (m *Manager) Node(name string) (*Node, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	n, ok := m.nodes[name]
	return n, ok
}

// Reload 换用新的节点列表。配置没有变化的节点保留会话和连接。
func (m *Manager) Reload(nodes []config.Node) ReloadReport {
	m.reload.Lock()
	defer m.reload.Unlock()
	var r ReloadReport
	var gone []*Node
	next, order := make(map[string]*Node, len(nodes)), make([]string, 0, len(nodes))
	m.mu.Lock()
	for _, c := range nodes {
		order = append(order, c.Name)
		old, ok := m.nodes[c.Name]
		switch {
		case ok && old.cfg.Equal(c):
			next[c.Name] = old
			r.Kept = append(r.Kept, c.Name)
			continue
		case ok:
			gone = append(gone, old)
			r.Changed = append(r.Changed, c.Name)
		default:
			r.Added = append(r.Added, c.Name)
		}
		next[c.Name] = newNode(c, m.connect, m.timing)
	}
	for name, old := range m.nodes {
		if _, ok := next[name]; !ok {
			gone = append(gone, old)
			r.Removed = append(r.Removed, name)
		}
	}
	m.nodes, m.order = next, order
	m.mu.Unlock()
	slices.Sort(r.Removed)
	closeAll(gone)
	return r
}

func closeAll(nodes []*Node) {
	var wg sync.WaitGroup
	for _, n := range nodes {
		wg.Go(func() { _ = n.Close() })
	}
	wg.Wait()
}

// Status 按配置顺序返回全部节点的状态。
func (m *Manager) Status() []Status {
	m.mu.RLock()
	nodes := make([]*Node, 0, len(m.order))
	for _, name := range m.order {
		nodes = append(nodes, m.nodes[name])
	}
	m.mu.RUnlock()
	out := make([]Status, len(nodes))
	for i, n := range nodes {
		out[i] = n.Status()
	}
	return out
}

// Close 关闭全部节点。
func (m *Manager) Close() { m.Reload(nil) }
