// SPDX-License-Identifier: GPL-3.0-or-later

package include

import (
	"github.com/sagernet/sing-box/adapter/outbound"
	"github.com/sagernet/sing-box/protocol/weft"
)

func registerWeftOutbound(registry *outbound.Registry) { weft.RegisterOutbound(registry) }
