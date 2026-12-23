// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package control

import "net"

// listenPrivate 依赖所在目录的访问控制；用户目录默认只有本人可以访问。
func listenPrivate(path string) (net.Listener, error) { return net.Listen("unix", path) }
