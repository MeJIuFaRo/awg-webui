package main

import (
	"log"
	"runtime"
	"sync/atomic"
	"time"
)

// Also built into amneziawg-go. Never render its format strings or arguments:
// they can contain peer names, keys, remote addresses and arbitrary errors.
// The pinned daemon calls both hooks concurrently from packet workers.
type awgLog struct {
	enabled func(string) bool
	output  *log.Logger
	started time.Time

	handshakesRX, handshakesTX, keepalivesRX, rejected atomic.Uint64
	tunErrors, udpErrors, handshakeErrors, otherErrors atomic.Uint64

	// Only the reporting goroutine touches deadlines.
	nextDebug, nextError time.Time
}

func (d *awgLog) verbose(format string, _ ...any) {
	if !d.enabled("DEBUG") {
		return
	}
	switch format {
	case "%v - Received handshake initiation", "%v - Received handshake response":
		d.handshakesRX.Add(1)
	case "%v - Sending handshake initiation", "%v - Sending handshake response":
		d.handshakesTX.Add(1)
	case "%v - Receiving keepalive packet":
		d.keepalivesRX.Add(1)
	case "Received packet with invalid mac1", "Received invalid initiation message from %s", "Received invalid response message from %s":
		d.rejected.Add(1)
	}
}

func (d *awgLog) failure(format string, _ ...any) {
	if !d.enabled("ERROR") {
		return
	}
	// TUN and UAPI startup failures exit immediately without flushing counters.
	switch format {
	case "Failed to create TUN device: %v":
		d.output.Print("ERROR amneziawg-go TUN setup failed")
	case "UAPI listen error: %v", "Failed to listen on uapi socket: %v":
		d.output.Print("ERROR amneziawg-go control socket setup failed")
	case "Failed to read packet from TUN device: %v", "Failed to write packets to TUN device: %v":
		d.tunErrors.Add(1)
	case "Unable to update bind: %v", "Bind close failed: %v", "%v - Failed to send data packets: %v":
		d.udpErrors.Add(1)
	case "Failed to decode initiation message", "Failed to decode response message",
		"%v - Failed to send handshake initiation: %v", "%v - Failed to send handshake response: %v",
		"%v - Failed to derive keypair: %v":
		d.handshakeErrors.Add(1)
	default:
		d.otherErrors.Add(1)
	}
}

// Drain disabled levels too, so old events aren't replayed after re-enabling.
func (d *awgLog) report(now time.Time) {
	if enabled := d.enabled("ERROR"); !enabled || !now.Before(d.nextError) {
		tun, udp := d.tunErrors.Swap(0), d.udpErrors.Swap(0)
		handshake, other := d.handshakeErrors.Swap(0), d.otherErrors.Swap(0)
		if !enabled {
			d.nextError = time.Time{}
		} else if tun+udp+handshake+other != 0 {
			d.output.Printf("ERROR amneziawg-go failures tun=%d udp=%d handshake=%d other=%d", tun, udp, handshake, other)
			d.nextError = now.Add(10 * time.Second)
		}
	}
	if enabled := d.enabled("DEBUG"); !enabled || !now.Before(d.nextDebug) {
		rx, tx := d.handshakesRX.Swap(0), d.handshakesTX.Swap(0)
		keepalives, rejected := d.keepalivesRX.Swap(0), d.rejected.Swap(0)
		if !enabled {
			d.nextDebug = time.Time{}
		} else {
			d.output.Printf("DEBUG amneziawg-go uptime_s=%d goroutines=%d handshakes_rx=%d handshakes_tx=%d keepalives_rx=%d rejected=%d",
				int64(now.Sub(d.started).Seconds()), runtime.NumGoroutine(), rx, tx, keepalives, rejected)
			d.nextDebug = now.Add(time.Minute)
		}
	}
}
