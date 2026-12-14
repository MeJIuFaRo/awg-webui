package main

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	qr "github.com/skip2/go-qrcode"
)

const qrPixels = 1440

// AmneziaVPN reads a Qt QDataStream header even for a single complete frame.
func amneziaFrame(payload []byte, count, index int) (*qr.QRCode, error) {
	header := binary.BigEndian.AppendUint16(nil, 1984)
	header = append(header, byte(count), byte(index))
	header = binary.BigEndian.AppendUint32(header, uint32(len(payload)))
	return qr.New(base64.RawURLEncoding.EncodeToString(append(header, payload...)), qr.Low)
}

func vpnFrames(link string) ([]*qr.QRCode, error) {
	encoded, ok := strings.CutPrefix(link, "vpn://")
	data, err := base64.RawURLEncoding.DecodeString(encoded)
	if !ok || err != nil || len(data) < 5 {
		return nil, errors.New("invalid connection link")
	}
	// Test the actual encoded frame, including the header and Base64 overhead.
	// 850 bytes is the upstream exporter's chunk size, not the QR capacity.
	if single, err := amneziaFrame(data, 1, 0); err == nil {
		return []*qr.QRCode{single}, nil
	}
	const chunk = 850
	count := (len(data) + chunk - 1) / chunk
	if count > 255 {
		return nil, errors.New("too many QR frames")
	}
	frames := make([]*qr.QRCode, count)
	for i := range frames {
		frames[i], err = amneziaFrame(data[i*chunk:min(len(data), (i+1)*chunk)], count, i)
		if err != nil {
			return nil, err
		}
	}
	return frames, nil
}

func pngURL(code *qr.QRCode) (string, error) {
	b, err := code.PNG(qrPixels)
	if err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(b), nil
}

// Render in the web service so the running VPN agent can stay online.
// Older agents also return their own low-resolution QR images. Ignore them.
func profileResponse(w http.ResponseWriter, src io.Reader) {
	var p struct {
		Config string `json:"config"`
		URL    string `json:"url"`
	}
	if json.NewDecoder(src).Decode(&p) != nil || p.Config == "" {
		failure(w, 502, "Не удалось получить профиль")
		return
	}
	frames, err := vpnFrames(p.URL)
	if err != nil {
		failure(w, 502, "Некорректная ссылка подключения")
		return
	}
	images := make([]string, len(frames))
	for i, frame := range frames {
		images[i], err = pngURL(frame)
		if err != nil {
			failure(w, 500, "Не удалось создать QR-код")
			return
		}
	}
	// Native .conf is always a plain QR. For very long files the UI offers
	// download and the paged AmneziaVPN format instead.
	var native string
	if code, err := qr.New(p.Config, qr.Low); err == nil {
		native, err = pngURL(code)
		if err != nil {
			failure(w, 500, "Не удалось создать QR-код")
			return
		}
	}
	respond(w, 200, object{"config": p.Config, "url": p.URL, "qr": native, "vpnQR": images})
}
