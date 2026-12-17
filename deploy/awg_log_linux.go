// Compiled into the pinned AmneziaWG main package by deploy/Dockerfile.
package main

import (
	"log"
	"os"
	"time"

	"github.com/amnezia-vpn/amneziawg-go/v3/device"
	"github.com/amnezia-vpn/amneziawg-go/v3/loglevel"
)

func newAWGLogger(level int, prepend string) *device.Logger {
	if os.Getenv("AWG_LOG_FD") != "3" {
		return device.NewLogger(level, prepend)
	}
	loglevel.Start()
	diagnostics := &awgLog{
		enabled: loglevel.Enabled,
		output:  log.New(os.NewFile(3, "awg-logging"), "", 0),
		started: time.Now(),
	}
	go func() {
		ticker := time.NewTicker(time.Second)
		for now := range ticker.C {
			diagnostics.report(now)
		}
	}()
	return &device.Logger{Verbosef: diagnostics.verbose, Errorf: diagnostics.failure}
}
