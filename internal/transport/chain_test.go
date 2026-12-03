package transport

import (
	"bytes"
	"context"
	"io"
	"net"
	"testing"
	"time"

	"phantom/internal/tunnel"
)

// streamNetConn is the least of internal/chain's adapter that TLS needs
// (that package imports this one, so the test can't use it directly).
type streamNetConn struct{ *tunnel.Stream }

func (streamNetConn) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (streamNetConn) RemoteAddr() net.Addr             { return &net.TCPAddr{} }
func (streamNetConn) SetDeadline(time.Time) error      { return nil }
func (streamNetConn) SetReadDeadline(time.Time) error  { return nil }
func (streamNetConn) SetWriteDeadline(time.Time) error { return nil }

// Entry and exit split: the client connects to the entry only, and through
// a stream there runs a whole Phantom session with the exit, which is where
// the traffic leaves.
func TestDialViaRunsASessionThroughAnotherServer(t *testing.T) {
	entry := startTunnelServer(t, "entry.test", []string{"h2", "http/1.1"})
	exit := startTunnelServer(t, "exit.test", []string{"h2", "http/1.1"})
	echo := startEchoServer(t)

	entryPool := NewConnPool(2, NewFailoverDialer(&TLSClientConfig{
		Domain: "entry.test", ServerAddr: entry.addr, PSK: entry.psk, ServerPub: entry.pub, rootCAs: entry.roots,
	}))
	defer entryPool.Close()

	viaCalls := 0
	exitPool := NewConnPool(2, NewFailoverDialer(&TLSClientConfig{
		Domain: "exit.test", ServerAddr: exit.addr, PSK: exit.psk, ServerPub: exit.pub, rootCAs: exit.roots,
		DialVia: func(ctx context.Context, addr string) (net.Conn, error) {
			viaCalls++
			mux, err := entryPool.Get(ctx)
			if err != nil {
				return nil, err
			}
			s, err := mux.Open(addr)
			if err != nil {
				return nil, err
			}
			return streamNetConn{s}, nil
		},
	}))
	defer exitPool.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	mux, err := exitPool.Get(ctx)
	if err != nil {
		t.Fatalf("exit through entry: %v", err)
	}
	if viaCalls == 0 {
		t.Fatal("the exit was dialed directly, not through the entry")
	}
	select {
	case <-entry.tunnel:
	default:
		t.Fatal("the entry never carried a tunnel")
	}
	select {
	case <-exit.tunnel:
	default:
		t.Fatal("the exit never carried a tunnel")
	}

	s, err := mux.Open(echo)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	payload := bytes.Repeat([]byte("chained "), 4096)
	go s.Write(payload)
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(s, got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("echo through entry and exit came back different")
	}
}
