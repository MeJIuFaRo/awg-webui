package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

var nonInternet = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" ||
		(ip.Is6() && ip.As16()[0]&0xe0 != 0x20) {
		return false
	}
	for _, reserved := range nonInternet {
		if reserved.Contains(ip) {
			return false
		}
	}
	return true
}

var errURL = errors.New("укажите публичный HTTP(S) URL без авторизации на стандартном порту")

func validURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 2048 || u.Hostname() == "" || u.User != nil ||
		u.Fragment != "" || strings.HasSuffix(u.Host, ":") ||
		!((u.Scheme == "https" && (u.Port() == "" || u.Port() == "443")) ||
			(u.Scheme == "http" && (u.Port() == "" || u.Port() == "80"))) {
		return errURL
	}
	host := canonical(u.Hostname())
	if ip, err := netip.ParseAddr(host); err == nil {
		if !publicIP(ip) {
			return errURL
		}
	} else if !validName(host) || !strings.Contains(host, ".") ||
		strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".localhost") {
		return errURL
	}
	return nil
}

// Pin the validated address in the dialer. A preliminary URL check alone
// would allow a second DNS lookup to resolve to a private destination.
func dialPublic(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, errURL
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return nil, errURL
	}
	locals, err := net.InterfaceAddrs()
	if err != nil {
		return nil, errURL
	}
	for _, ip := range ips {
		if !publicIP(ip) {
			return nil, errURL
		}
		for _, local := range locals {
			if p, err := netip.ParsePrefix(local.String()); err == nil && p.Addr().Unmap() == ip.Unmap() {
				return nil, errURL
			}
		}
	}
	d := &net.Dialer{Timeout: 4 * time.Second}
	for _, ip := range ips {
		conn, err := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, errors.New("сервер недоступен")
}

func download(ctx context.Context, raw string, limit int64) (string, error) {
	if err := validURL(raw); err != nil {
		return "", err
	}
	t := &http.Transport{
		DialContext: dialPublic, DisableKeepAlives: true, DisableCompression: true,
		TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 10 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
	}
	defer t.CloseIdleConnections()
	client := &http.Client{
		Timeout: 20 * time.Second, Transport: t,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > 3 || (via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme != "https") {
				return errURL
			}
			return validURL(req.URL.String())
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return "", errURL
	}
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "awg-webui-dns/1")
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, errURL) {
			return "", errURL
		}
		return "", errors.New("не удалось загрузить список, проверьте URL и доступность сервера")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Range") != "" ||
		strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
		return "", fmt.Errorf("неверный ответ источника, HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength == 0 || resp.ContentLength > limit {
		return "", fmt.Errorf("пустой список или размер превышает %d МиБ", limit>>20)
	}
	var body strings.Builder
	if resp.ContentLength > 0 {
		body.Grow(int(resp.ContentLength))
	}
	n, err := io.Copy(&body, io.LimitReader(resp.Body, limit+1))
	if err != nil || n == 0 || n > limit || (resp.ContentLength > 0 && n != resp.ContentLength) {
		return "", fmt.Errorf("загрузка оборвалась или превышен лимит %d МиБ", limit>>20)
	}
	return body.String(), nil
}
