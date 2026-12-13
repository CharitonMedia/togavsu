package netpolicy

import (
	"io"
	"net"
	"testing"
)

type testPeerConn struct {
	net.Conn
	peer          net.Addr
	reads, closes int
}

func (c *testPeerConn) RemoteAddr() net.Addr     { return c.peer }
func (c *testPeerConn) Read([]byte) (int, error) { c.reads++; return 0, io.EOF }
func (c *testPeerConn) Close() error             { c.closes++; return nil }

type testPeerListener struct {
	net.Listener
	conns []net.Conn
}

func (l *testPeerListener) Accept() (net.Conn, error) {
	if len(l.conns) == 0 {
		return nil, net.ErrClosed
	}
	c := l.conns[0]
	l.conns = l.conns[1:]
	return c, nil
}

func TestPeerListenerRefusesBeforeRead(t *testing.T) {
	blocked, allowed := &testPeerConn{}, &testPeerConn{}
	listener := PeerListener{Listener: &testPeerListener{conns: []net.Conn{blocked, allowed}}, Allow: func(a net.Addr) bool { return a == allowed.peer }}
	blocked.peer = &net.TCPAddr{IP: net.ParseIP("127.0.0.1")}
	allowed.peer = &net.TCPAddr{IP: net.ParseIP("172.18.0.2")}
	conn, err := listener.Accept()
	if err != nil || conn != allowed || blocked.closes != 1 || blocked.reads != 0 || allowed.closes != 0 {
		t.Fatalf("conn=%v err=%v blocked=%+v allowed=%+v", conn, err, blocked, allowed)
	}
	if _, err := listener.Accept(); err != net.ErrClosed {
		t.Fatal(err)
	}
	unknown := &testPeerConn{}
	listener = PeerListener{Listener: &testPeerListener{conns: []net.Conn{unknown}}}
	if _, err := listener.Accept(); err != net.ErrClosed || unknown.closes != 1 || unknown.reads != 0 {
		t.Fatalf("unknown=%+v err=%v", unknown, err)
	}
}
