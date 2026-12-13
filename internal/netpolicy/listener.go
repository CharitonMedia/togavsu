package netpolicy

import "net"

// PeerListener closes refused connections before a server can read from them.
// A missing policy refuses every peer.
type PeerListener struct {
	net.Listener
	Allow func(net.Addr) bool
}

func (l PeerListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if l.Allow != nil && l.Allow(conn.RemoteAddr()) {
			return conn, nil
		}
		_ = conn.Close()
	}
}
