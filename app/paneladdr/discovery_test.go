package paneladdr

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestConfiguredLANIPs(t *testing.T) {
	tests := []struct {
		value string
		want  []string
		auto  bool
	}{
		{value: "", want: []string{"192.168.10.1"}, auto: true},
		{value: " auto\t", want: []string{"192.168.10.1"}, auto: true},
		{value: "off"},
		{value: "192.168.50.10, 10.20.30.40, 172.31.0.9,192.168.50.10", want: []string{"10.20.30.40", "172.31.0.9", "192.168.50.10"}},
	}
	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			called := false
			got, err := configuredLANIPs(tt.value, func() ([]netip.Addr, error) {
				called = true
				return []netip.Addr{netip.MustParseAddr("192.168.10.1")}, nil
			})
			if err != nil || called != tt.auto || !slices.Equal(sortedLANIPs(got), tt.want) {
				t.Fatalf("got %v, detection called %v, error %v", got, called, err)
			}
		})
	}
}

func TestConfiguredLANIPsRejectsInvalidAddresses(t *testing.T) {
	for _, value := range []string{
		"on", "10.0.0.1,", ",10.0.0.1", "10.0.0.1,,10.0.0.2",
		"10.0.0.1:443", "10.0.0.1/24", "10.0.0.1\nbind 0.0.0.0",
		"127.0.0.1", "169.254.1.2", "100.64.0.1", "172.32.0.1", "8.8.8.8",
		"fd00::1", "::ffff:192.168.1.1",
	} {
		if got, err := configuredLANIPs(value, nil); err == nil {
			t.Errorf("accepted %q as %v", value, got)
		}
	}
}

func TestInterfaceLANIPs(t *testing.T) {
	interfaces := []net.Interface{
		{Name: "enp2s0", Flags: net.FlagUp},
		{Name: "br0", Flags: net.FlagUp},
		{Name: "br-lan", Flags: net.FlagUp},
		{Name: "bond0", Flags: net.FlagUp},
		{Name: "vlan10", Flags: net.FlagUp},
		{Name: "enp2s0.20", Flags: net.FlagUp},
		{Name: "enp3s0"},
		{Name: "lo", Flags: net.FlagUp | net.FlagLoopback},
		{Name: "remote", Flags: net.FlagUp | net.FlagPointToPoint},
	}
	for _, name := range []string{
		"docker0", "br-abcdef123456", "veth0", "amn0", "awg0", "wg0", "tun0", "tap0",
		"tailscale0", "ztabc", "ovpn0", "virbr0", "cni0", "warp0",
	} {
		interfaces = append(interfaces, net.Interface{Name: name, Flags: net.FlagUp})
	}
	input := map[string][]string{
		"enp2s0":    {"192.168.1.10/24", "8.8.8.8/24", "169.254.1.1/16", "fd00::1/64", "::ffff:192.168.2.1/128"},
		"br0":       {"192.168.1.2/24", "172.16.0.1/24"},
		"br-lan":    {"192.168.10.1/24"},
		"bond0":     {"172.31.0.1/24"},
		"vlan10":    {"10.2.0.1/24", "192.168.1.2/24"},
		"enp2s0.20": {"10.20.0.1/24"},
	}
	got, err := interfaceLANIPs(interfaces, func(iface *net.Interface) ([]net.Addr, error) {
		values, ok := input[iface.Name]
		if !ok {
			t.Fatalf("queried addresses on %s", iface.Name)
		}
		var addrs []net.Addr
		for _, value := range values {
			ip, network, err := net.ParseCIDR(value)
			if err != nil {
				t.Fatal(err)
			}
			network.IP = ip
			addrs = append(addrs, network)
		}
		return addrs, nil
	})
	want := []string{"10.2.0.1", "10.20.0.1", "172.16.0.1", "172.31.0.1", "192.168.1.2", "192.168.1.10", "192.168.10.1"}
	if err != nil || !slices.Equal(sortedLANIPs(got), want) {
		t.Fatalf("got %v (%v), want %v", got, err, want)
	}
}

func TestInterfaceLANIPsReturnsAddressError(t *testing.T) {
	failed := errors.New("address lookup failed")
	interfaces := []net.Interface{{Name: "eth0", Flags: net.FlagUp}}
	_, err := interfaceLANIPs(interfaces, func(*net.Interface) ([]net.Addr, error) {
		return nil, failed
	})
	if !errors.Is(err, failed) {
		t.Fatalf("got %v, want %v", err, failed)
	}
}

func TestLANIPsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lan-ips")
	if got, err := readLANIPs(path); err != nil || got != nil {
		t.Fatalf("missing file: got %#v (%v), want nil", got, err)
	}
	addresses := []netip.Addr{
		netip.MustParseAddr("192.168.1.10"),
		netip.MustParseAddr("10.0.0.1"),
		netip.MustParseAddr("192.168.1.2"),
		netip.MustParseAddr("10.0.0.1"),
	}
	if err := writeLANIPs(path, addresses); err != nil {
		t.Fatal(err)
	}
	const wantFile = "10.0.0.1\n192.168.1.2\n192.168.1.10\n"
	if got, err := os.ReadFile(path); err != nil || string(got) != wantFile {
		t.Fatalf("file: got %q (%v), want %q", got, err, wantFile)
	}
	want := []string{"10.0.0.1", "192.168.1.2", "192.168.1.10"}
	if got, err := readLANIPs(path); err != nil || !slices.Equal(got, want) {
		t.Fatalf("file: got %v (%v), want %v", got, err, want)
	}
	if err := writeLANIPs(path, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := readLANIPs(path); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty file: got %#v (%v), want an empty slice", got, err)
	}
	for _, data := range []string{
		"10.0.0.1\n8.8.8.8\n", "10.0.0.1\nbind 0.0.0.0\n", "10.0.0.1\n\n",
	} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := readLANIPs(path); err == nil {
			t.Errorf("accepted %q as %v", data, got)
		}
	}
}
