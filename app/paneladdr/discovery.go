// Package paneladdr shares the host's LAN addresses with the isolated TLS service.
package paneladdr

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const lanIPsPath = "/panel/lan-ips"

var dockerBridgeName = regexp.MustCompile(`^br-[0-9a-f]{12}$`)

func Discover() error {
	addresses, err := configuredLANIPs(os.Getenv("WEB_LAN_IPS"), automaticLANIPs)
	if err != nil {
		return err
	}
	return writeLANIPs(lanIPsPath, addresses)
}

func configuredLANIPs(value string, detect func() ([]netip.Addr, error)) ([]netip.Addr, error) {
	value = strings.Trim(value, " \t")
	switch value {
	case "", "auto":
		return detect()
	case "off":
		return nil, nil
	}
	addresses, err := parseLANIPs(strings.Split(value, ","))
	if err != nil {
		return nil, fmt.Errorf("WEB_LAN_IPS: %w", err)
	}
	return addresses, nil
}

func automaticLANIPs() ([]netip.Addr, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("list network interfaces: %w", err)
	}
	return interfaceLANIPs(interfaces, (*net.Interface).Addrs)
}

func interfaceLANIPs(interfaces []net.Interface, addrs func(*net.Interface) ([]net.Addr, error)) ([]netip.Addr, error) {
	var addresses []netip.Addr
	for _, iface := range interfaces {
		if !isLANInterface(iface) {
			continue
		}
		ifaceAddrs, err := addrs(&iface)
		if err != nil {
			return nil, fmt.Errorf("list addresses for %s: %w", iface.Name, err)
		}
		for _, addr := range ifaceAddrs {
			var ip net.IP
			switch addr := addr.(type) {
			case *net.IPNet:
				if _, bits := addr.Mask.Size(); bits == net.IPv4len*8 {
					ip = addr.IP
				}
			case *net.IPAddr:
				ip = addr.IP
			}
			address, _ := netip.AddrFromSlice(ip.To4())
			if isLANIPv4(address) {
				addresses = append(addresses, address)
			}
		}
	}
	return addresses, nil
}

func isLANInterface(iface net.Interface) bool {
	if iface.Flags&net.FlagUp == 0 || iface.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 {
		return false
	}
	name := strings.ToLower(iface.Name)
	if dockerBridgeName.MatchString(name) {
		return false
	}
	// Linux leaves ordinary bridges, bonds and VLANs under their configured names.
	for _, prefix := range [...]string{
		"docker", "veth", "amn", "virbr", "podman", "cni", "flannel", "cali", "weave", "lxc",
		"wg", "awg", "wireguard", "tun", "tap", "tailscale", "zt", "vpn", "ovpn", "tinc", "ppp",
		"utun", "warp", "nordlynx", "gre", "sit", "ipip", "ip6tnl", "erspan", "vxlan", "geneve",
	} {
		if strings.HasPrefix(name, prefix) {
			return false
		}
	}
	return true
}

func isLANIPv4(address netip.Addr) bool {
	return address.Is4() && address.IsPrivate()
}

func parseLANIPs(values []string) ([]netip.Addr, error) {
	addresses := make([]netip.Addr, 0, len(values))
	for _, value := range values {
		address, err := netip.ParseAddr(strings.Trim(value, " \t"))
		if err != nil || !isLANIPv4(address) {
			return nil, fmt.Errorf("expected a private IPv4 address, got %q", value)
		}
		addresses = append(addresses, address)
	}
	return addresses, nil
}

func sortedLANIPs(addresses []netip.Addr) []string {
	slices.SortFunc(addresses, netip.Addr.Compare)
	addresses = slices.Compact(addresses)
	result := make([]string, len(addresses))
	for i, address := range addresses {
		result[i] = address.String()
	}
	return result
}

func writeLANIPs(path string, addresses []netip.Addr) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".lan-ips-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	lines := sortedLANIPs(addresses)
	if len(lines) > 0 {
		_, err = f.WriteString(strings.Join(lines, "\n") + "\n")
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func Read() ([]string, error) {
	return readLANIPs(lanIPsPath)
}

// A missing file leaves existing installations in legacy mode.
func readLANIPs(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return []string{}, nil
	}
	addresses, err := parseLANIPs(strings.Split(strings.TrimSuffix(string(data), "\n"), "\n"))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return sortedLANIPs(addresses), nil
}
