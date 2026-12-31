package main

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"
)

func params(c config, server bool) string {
	var b strings.Builder
	keys := []string{}
	for k := range c.Params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if server && strings.HasPrefix(k, "I") {
			continue
		}
		fmt.Fprintf(&b, "%s = %s\n", k, c.Params[k])
	}
	return b.String()
}

func serverConfig(c config, key string, clients []peer) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Interface]\nPrivateKey = %s\nListenPort = %d\n%s", key, c.Port, params(c, true))
	for _, p := range clients {
		if p.Enabled {
			fmt.Fprintf(&b, "\n[Peer]\nPublicKey = %s\nPresharedKey = %s\nAllowedIPs = %s/32\n", p.Public, p.PSK, p.IP)
		}
	}
	return b.String()
}

// Qt qCompress prefixes zlib data with the original length (big endian).
func connectionLink(payload object) string {
	raw, _ := json.Marshal(payload)
	var b bytes.Buffer
	binary.Write(&b, binary.BigEndian, uint32(len(raw)))
	z, _ := zlib.NewWriterLevel(&b, 8)
	z.Write(raw)
	z.Close()
	return "vpn://" + base64.RawURLEncoding.EncodeToString(b.Bytes())
}

func awgServerSettings(c config) object {
	subnet := netip.MustParsePrefix(c.Subnet)
	server := object{"port": strconv.Itoa(c.Port), "protocol_version": "3.1", "transport_proto": "udp", "subnet_address": subnet.Addr().String(), "subnet_cidr": strconv.Itoa(subnet.Bits())}
	for k, v := range c.Params {
		server[k] = v
	}
	return server
}

// AmneziaVPN creates an independent peer on first use of an admin profile.
// Only the browser adds SSH credentials. No server or peer private key,
// last_config or Relay override belongs in this template.
func nativeAdminTemplate(c config) object {
	return object{"format_version": 1, "description": "AWG " + c.Host, "hostName": c.Host,
		"dns1": c.DNS, "defaultContainer": "amnezia-awg2",
		"containers": []object{{"container": "amnezia-awg2", "awg": awgServerSettings(c)}}}
}

func profile(c config, serverPub string, p peer) object {
	host, port := c.Host, c.Port
	if c.Cascade != "" {
		host = c.Cascade
	}
	if c.CascadePort != 0 {
		port = c.CascadePort
	}
	native := fmt.Sprintf("[Interface]\nAddress = %s/32\nDNS = %s\nMTU = %d\nPrivateKey = %s\n%s\n[Peer]\nPublicKey = %s\nPresharedKey = %s\nAllowedIPs = %s\nEndpoint = %s:%d\nPersistentKeepalive = %s\n", p.IP, c.DNS, c.MTU, p.Private, params(c, false), serverPub, p.PSK, c.Allowed, host, port, c.Keepalive)
	server := awgServerSettings(c)
	client := object{"config": native, "hostName": c.Host, "port": c.Port, "client_ip": p.IP, "client_priv_key": p.Private, "client_pub_key": p.Public, "server_pub_key": serverPub, "psk_key": p.PSK, "clientId": p.Public, "allowed_ips": strings.Split(c.Allowed, ","), "persistent_keep_alive": c.Keepalive, "mtu": strconv.Itoa(c.MTU)}
	for k, v := range c.Params {
		client[k] = v
	}
	for _, m := range []object{server, client} {
		if c.Cascade != "" {
			m["cascade_endpoint"] = c.Cascade
		}
		if c.CascadePort != 0 {
			m["cascade_port"] = strconv.Itoa(c.CascadePort)
		}
	}
	b, _ := json.Marshal(client)
	server["last_config"] = string(b)
	link := connectionLink(object{"format_version": 1, "description": p.Name, "hostName": c.Host, "dns1": c.DNS, "defaultContainer": "amnezia-awg2", "containers": []object{{"container": "amnezia-awg2", "awg": server}}})
	return object{"config": native, "url": link}
}
