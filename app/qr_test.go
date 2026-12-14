package main

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"image/png"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	qr "github.com/skip2/go-qrcode"
)

// Read the packet fields as parseQrCodeChunk does in AmneziaVPN 5.1.1.10.
func checkFrames(t *testing.T, link string, single bool) int {
	t.Helper()
	frames, err := vpnFrames(link)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) == 0 || (len(frames) == 1) != single {
		t.Fatalf("want single=%v, got %d codes", single, len(frames))
	}
	data := []byte{}
	for i, frame := range frames {
		b, e := base64.RawURLEncoding.DecodeString(frame.Content)
		if e != nil || len(b) < 9 || binary.BigEndian.Uint16(b) != 1984 || int(b[2]) != len(frames) || int(b[3]) != i || int(binary.BigEndian.Uint32(b[4:])) != len(b)-8 {
			t.Fatalf("bad QR header %d", i)
		}
		if !single && len(b) > 858 {
			t.Fatal("oversized fallback chunk")
		}
		data = append(data, b[8:]...)
	}
	if "vpn://"+base64.RawURLEncoding.EncodeToString(data) != link {
		t.Fatal("profile changed during QR encoding")
	}
	return len(frames)
}

func checkImage(t *testing.T, s string) {
	t.Helper()
	encoded, ok := strings.CutPrefix(s, "data:image/png;base64,")
	b, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || !ok {
		t.Fatal("bad image")
	}
	img, err := png.DecodeConfig(bytes.NewReader(b))
	if err != nil || img.Width != 1440 || img.Height != 1440 {
		t.Fatal("wrong QR dimensions")
	}
}
func checkProfileImages(t *testing.T, m object) {
	t.Helper()
	link := m["url"].(string)
	raw, _ := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(link, "vpn://"))
	if len(raw) <= 850 {
		t.Fatal("test needs a profile that used to split")
	}
	checkFrames(t, link, true)
	native, err := qr.New(m["config"].(string), qr.Low)
	if err != nil {
		t.Fatal(err)
	}
	wantNative, err := pngURL(native)
	if err != nil {
		t.Fatal(err)
	}
	// Exercise the HTTP path against the old agent format as well as a new one.
	for _, old := range []bool{false, true} {
		if old {
			m["qr"] = "old"
			m["vpnQR"] = []string{"old1", "old2"}
		}
		b, _ := json.Marshal(m)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(b) }))
		defer server.Close()
		client := server.Client()
		client.Transport = routeTestAgent{server.URL, client.Transport}
		mux := http.NewServeMux()
		mux.HandleFunc("POST /api/v1/clients/{id}/profile", (&webServer{}).proxy(client))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/clients/test/profile", strings.NewReader("{}")))
		var r struct {
			Config, URL, QR string
			VPNQR           []string
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &r) != nil || r.Config != m["config"] || r.URL != link || len(r.VPNQR) != 1 {
			t.Fatalf("bad profile response, old=%v", old)
		}
		if r.QR != wantNative {
			t.Fatalf("native QR code does not match the exported configuration, old=%v", old)
		}
		checkImage(t, r.QR)
		checkImage(t, r.VPNQR[0])
	}
}

type routeTestAgent struct {
	endpoint  string
	transport http.RoundTripper
}

func (a routeTestAgent) RoundTrip(r *http.Request) (*http.Response, error) {
	r.URL.Host = strings.TrimPrefix(a.endpoint, "http://")
	return a.transport.RoundTrip(r)
}
func TestQRCapacityAndFallback(t *testing.T) {
	rng := rand.New(rand.NewPCG(123, 456))
	data := make([]byte, 4700)
	for i := range data {
		data[i] = byte(rng.Uint32())
	}
	for _, n := range []int{849, 850, 851, 1060, 1850, 2600, 4700} {
		link := "vpn://" + base64.RawURLEncoding.EncodeToString(data[:n])
		checkFrames(t, link, n <= 1850)
	}
	long := connectionLink(object{"containers": []object{{"awg": base64.StdEncoding.EncodeToString(data)}}})
	count := checkFrames(t, long, false)
	raw, _ := json.Marshal(object{"config": strings.Repeat("x", 4500), "url": long})
	w := httptest.NewRecorder()
	profileResponse(w, bytes.NewReader(raw))
	var result struct {
		QR    string
		VPNQR []string
	}
	if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.QR != "" || len(result.VPNQR) != count || slices.Contains(result.VPNQR, "") {
		t.Fatal("incomplete fallback")
	}
	for _, p := range result.VPNQR {
		checkImage(t, p)
	}
}
func TestQRRejectsBadLink(t *testing.T) {
	for _, s := range []string{"", "vpn://", "vpn://?", "abcde"} {
		if _, err := vpnFrames(s); err == nil {
			t.Fatal("accepted invalid link")
		}
	}
}
