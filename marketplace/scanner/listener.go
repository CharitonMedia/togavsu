package scanner

import (
	"net"

	"github.com/CharitonMedia/togavsu/internal/netpolicy"
)

// APIListener refuses tool requests that bypass the environment proxy for
// localhost or a loopback literal. Marketplace peers use the Docker network.
func APIListener(listener net.Listener) net.Listener {
	return netpolicy.PeerListener{Listener: listener, Allow: func(addr net.Addr) bool {
		peer, ok := addr.(*net.TCPAddr)
		return ok && peer.IP != nil && !peer.IP.IsLoopback()
	}}
}
