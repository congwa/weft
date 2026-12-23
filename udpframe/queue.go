// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package udpframe

// Push 把 v 放入有缓冲的队列；队列已满时丢弃最旧的一个，返回是否发生丢弃。
// 实时流量需要最新的数据，不需要迟到的数据。
func Push[T any](q chan T, v T) (dropped bool) {
	for {
		select {
		case q <- v:
			return dropped
		default:
		}
		select {
		case <-q:
			dropped = true
		default:
		}
	}
}
