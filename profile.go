package main

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	qr "github.com/skip2/go-qrcode"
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

func qrPNG(s string) string {
	b, e := qr.Encode(s, qr.Low, 720)
	if e != nil {
		return ""
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(b)
}

// Qt qCompress prefixes zlib data with the original length (big endian).
func connectionLink(payload object) (string, []string) {
	raw, _ := json.Marshal(payload)
	var b bytes.Buffer
	binary.Write(&b, binary.BigEndian, uint32(len(raw)))
	z, _ := zlib.NewWriterLevel(&b, 8)
	z.Write(raw)
	z.Close()
	series := []string{}
	data := b.Bytes()
	const chunk = 850
	count := (len(data) + chunk - 1) / chunk
	for i := 0; i < count; i++ {
		part := data[i*chunk : min(len(data), (i+1)*chunk)]
		header := binary.BigEndian.AppendUint16(nil, 1984)
		header = append(header, byte(count), byte(i))
		header = binary.BigEndian.AppendUint32(header, uint32(len(part)))
		series = append(series, qrPNG(base64.RawURLEncoding.EncodeToString(append(header, part...))))
	}
	return "vpn://" + base64.RawURLEncoding.EncodeToString(data), series
}

func profile(c config, serverPub string, p peer) object {
	host, port := c.Host, c.Port
	if c.Cascade != "" {
		host = c.Cascade
	}
	if c.CascadePort != 0 {
		port = c.CascadePort
	}
	// AmneziaVPN 5.1.1.10 extracts DNS only when two IPv4 addresses are
	// present. Keep both slots on the same per-peer filtering endpoint.
	native := fmt.Sprintf("[Interface]\nAddress = %s/32\nDNS = %s, %s\nMTU = %d\nPrivateKey = %s\n%s\n[Peer]\nPublicKey = %s\nPresharedKey = %s\nAllowedIPs = %s\nEndpoint = %s:%d\nPersistentKeepalive = %s\n", p.IP, c.DNS, c.DNS, c.MTU, p.Private, params(c, false), serverPub, p.PSK, c.Allowed, host, port, c.Keepalive)
	subnet := netip.MustParsePrefix(c.Subnet)
	server := object{"port": strconv.Itoa(c.Port), "protocol_version": "3.1", "transport_proto": "udp", "subnet_address": subnet.Addr().String(), "subnet_cidr": strconv.Itoa(subnet.Bits())}
	client := object{"config": native, "hostName": c.Host, "port": c.Port, "client_ip": p.IP, "client_priv_key": p.Private, "client_pub_key": p.Public, "server_pub_key": serverPub, "psk_key": p.PSK, "clientId": p.Public, "allowed_ips": strings.Split(c.Allowed, ","), "persistent_keep_alive": c.Keepalive, "mtu": strconv.Itoa(c.MTU)}
	for k, v := range c.Params {
		server[k] = v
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
	link, series := connectionLink(object{"format_version": 1, "description": p.Name, "hostName": c.Host, "dns1": c.DNS, "dns2": c.DNS, "defaultContainer": "amnezia-awg2", "containers": []object{{"container": "amnezia-awg2", "awg": server}}})
	return object{"config": native, "url": link, "qr": qrPNG(native), "vpnQR": series}
}
