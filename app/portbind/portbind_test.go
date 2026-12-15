package portbind

import (
	"net"
	"path/filepath"
	"testing"
	"time"
)

func testBroker(t *testing.T, fixed int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bind.sock")
	l, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: path, Net: "unixpacket"})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		serve(l, fixed)
	}()
	t.Cleanup(func() { l.Close(); <-done })
	if err := Check(path); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReserveTransfersBoundSockets(t *testing.T) {
	path := testBroker(t, 0)
	port, err := Reserve(path, 0)
	if err != nil || port < first || port >= first+count {
		t.Fatalf("choose port: %d %v", port, err)
	}
	if files, err := bind(port); err == nil {
		closeFiles(files)
		t.Fatal("port not held before handoff")
	}
	if again, err := Reserve(path, port); err != nil || again != port {
		t.Fatalf("reservation lost: %d %v", again, err)
	}
	sockets, err := Open(path, port)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, s := range sockets {
			s.Close()
		}
	}()
	for i, s := range sockets {
		loopback := []string{"127.0.0.1", "::1"}[i]
		client, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: net.ParseIP(loopback), Port: port})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		if _, err := client.Write([]byte("check")); err != nil {
			t.Fatal(err)
		}
		var buf [32]byte
		s.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, from, err := s.ReadFromUDP(buf[:])
		if err != nil || string(buf[:n]) != "check" || !from.IP.Equal(net.ParseIP(loopback)) {
			t.Fatalf("UDP socket %d failed to retain the sender: %v", i, err)
		}
	}
	if err := Probe(path, port); err == nil {
		t.Fatal("accepted a busy port")
	}
	for _, s := range sockets {
		s.Close()
	}
	if err := Probe(path, port); err != nil {
		t.Fatal(err)
	}
	files, err := bind(port)
	if err != nil {
		t.Fatal("preview kept the port open", err)
	}
	closeFiles(files)
}

func TestBrokerRejectsUnexpectedPorts(t *testing.T) {
	auto := testBroker(t, 0)
	for _, port := range []int{-1, 1053, 65536} {
		if _, err := Reserve(auto, port); err == nil {
			t.Fatalf("automatic mode accepted %d", port)
		}
	}
	fixed := testBroker(t, 44321)
	for _, port := range []int{0, 33123} {
		if _, err := Reserve(fixed, port); err == nil {
			t.Fatalf("manual port changed to %d", port)
		}
	}
}
