// Compiled into the pinned AmneziaWG conn package by deploy/Dockerfile.
package conn

import (
	"net"
	"os"
	"strconv"
	"syscall"

	"github.com/amnezia-vpn/amneziawg-go/v3/conn/portbind"
)

// Only the sockets live in the host network namespace. The tunnel, routes,
// DNS, firewall and the AmneziaWG process stay inside the VPN container.
func hostListeners(requested uint16) func(string, int) (*net.UDPConn, int, error) {
	path := os.Getenv("AWG_PORT_SOCKET")
	if path == "" {
		return listenNet // installations still running the older Compose file
	}
	port := int(requested)
	if port == 0 {
		// The interface can come up before the first syncconf.
		port, _ = strconv.Atoi(os.Getenv("AWG_INITIAL_PORT"))
	}
	sockets, err := portbind.Open(path, port)
	return func(network string, _ int) (*net.UDPConn, int, error) {
		if err != nil {
			return nil, 0, err
		}
		if network == "udp4" {
			return sockets[0], port, nil
		}
		if len(sockets) == 1 {
			return nil, port, syscall.EAFNOSUPPORT
		}
		return sockets[1], port, nil
	}
}
