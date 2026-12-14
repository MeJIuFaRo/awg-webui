package main

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestPeerEndpoints(t *testing.T) {
	list := []peer{
		{Public: "phone", Enabled: true, IP: "10.8.1.1"},
		{Public: "laptop", Enabled: true},
		{Public: "new", Enabled: true},
		{Public: "disabled"},
		{Public: "missing", Enabled: true},
	}
	fields := map[string]string{
		"transfer":          "phone\t20\t30\nlaptop\t7\t9\n",
		"latest-handshakes": "phone\t123\nlaptop\t456\nnew\t0\ndisabled\t456\nmissing\t123\n",
		"endpoints":         "unknown\t1.1.1.1:123\nlaptop\t100.64.0.1:123\nphone\t[2606:4700:4700::1111]:51820\nnew\t8.8.8.8:123\ndisabled\t8.8.8.8:123\nmissing\t(none)\n",
	}
	show := func(field string) (string, error) {
		if _, ok := fields[field]; !ok {
			t.Fatalf("unexpected awg show field %q", field)
		}
		return fields[field], nil
	}
	rx, tx, healthy := collectPeerStats(list, show)
	if !healthy || rx != 27 || tx != 39 || list[0].IP != "10.8.1.1" || list[0].Handshake != 123 {
		t.Fatal("endpoint collection changed the VPN address, handshake or counters")
	}
	data, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	var clients []object
	if err := json.Unmarshal(data, &clients); err != nil {
		t.Fatal(err)
	}
	if len(clients) != len(list) || clients[0]["endpointIp"] != "2606:4700:4700::1111" || clients[0]["endpointPublic"] != true ||
		clients[1]["endpointIp"] != "100.64.0.1" || clients[1]["endpointPublic"] != nil {
		t.Fatalf("incorrect client endpoints: %s", data)
	}
	for _, c := range clients[2:] {
		if c["endpointIp"] != nil || c["endpointPublic"] != nil {
			t.Fatalf("unexpected endpoint: %v", c)
		}
	}
}

func TestEndpointAddresses(t *testing.T) {
	for _, tc := range []struct {
		endpoint, ip string
		public       bool
	}{
		{"8.8.8.8:65535", "8.8.8.8", true},
		{"[::ffff:1.1.1.1]:123", "1.1.1.1", true},
		{"[::ffff:192.168.1.2]:123", "192.168.1.2", false},
		{"10.0.0.1:1", "10.0.0.1", false},
		{"172.31.0.1:1", "172.31.0.1", false},
		{"169.254.1.1:1", "169.254.1.1", false},
		{"203.0.113.1:1", "203.0.113.1", false},
		{"240.0.0.1:1", "240.0.0.1", false},
		{"[fe80::ab%eth0]:123", "fe80::ab", false},
		{"[fd00::1]:123", "fd00::1", false},
		{"[2001:db8::1]:123", "2001:db8::1", false},
		{"[3fff::1]:123", "3fff::1", false},
		{"[2002:7f00:1::]:123", "2002:7f00:1::", false},
		{"(none)", "", false},
		{"0.0.0.0:123", "", false},
		{"[::]:123", "", false},
		{"224.0.0.1:123", "", false},
		{"255.255.255.255:123", "", false},
		{"vpn.example.org:123", "", false},
		{"1.1.1.1", "", false},
		{"1.1.1.1:0", "", false},
		{"1.1.1.1:65536", "", false},
		{"1.1.1.1:123 extra", "", false},
	} {
		t.Run(tc.endpoint, func(t *testing.T) {
			list := []peer{{Public: "key", Enabled: true}}
			collectPeerStats(list, func(field string) (string, error) {
				switch field {
				case "latest-handshakes":
					return "key\t123", nil
				case "endpoints":
					return "key\t" + tc.endpoint, nil
				}
				return "", nil
			})
			if p := list[0]; p.EndpointIP != tc.ip || p.EndpointPublic != tc.public {
				t.Errorf("got %q public=%t, want %q public=%t", p.EndpointIP, p.EndpointPublic, tc.ip, tc.public)
			}
		})
	}
}

func TestEndpointFailurePreservesStats(t *testing.T) {
	list := []peer{{Public: "key", Enabled: true, EndpointIP: "1.1.1.1", EndpointPublic: true}}
	rx, tx, healthy := collectPeerStats(list, func(field string) (string, error) {
		switch field {
		case "transfer":
			return "key\t4\t8", nil
		case "latest-handshakes":
			return "key\t123", nil
		case "endpoints":
			return "key\t8.8.8.8:123", errors.New("command failed")
		}
		t.Fatalf("unexpected awg show field %q", field)
		return "", nil
	})
	p := list[0]
	if !healthy || rx != 4 || tx != 8 || p.RX != 4 || p.TX != 8 || p.Handshake != 123 || p.EndpointIP != "" || p.EndpointPublic {
		t.Fatal("endpoint error affected status or exposed partial output")
	}
}
