// Package portbind transfers bound Linux UDP sockets over a private Unix socket.
// Data packets go straight to AmneziaWG. No proxy is in the packet path.
package portbind

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"syscall"
	"time"
)

const Path = "/run/awg-port/bind.sock"

func request(path, op string, port int) (int, []*os.File, error) {
	c, err := net.DialTimeout("unixpacket", path, 3*time.Second)
	if err != nil {
		return 0, nil, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(4 * time.Second))
	if _, err := fmt.Fprintf(c, "%s %d", op, port); err != nil {
		return 0, nil, err
	}
	var data [64]byte
	oob := make([]byte, syscall.CmsgSpace(8))
	n, oobn, flags, _, err := c.(*net.UnixConn).ReadMsgUnix(data[:], oob)
	if err != nil {
		return 0, nil, err
	}
	var files []*os.File
	messages, err := syscall.ParseSocketControlMessage(oob[:oobn])
	if err != nil {
		return 0, nil, err
	}
	for i := range messages {
		fds, err := syscall.ParseUnixRights(&messages[i])
		if err != nil {
			closeFiles(files)
			return 0, nil, err
		}
		for _, fd := range fds {
			syscall.CloseOnExec(fd)
			files = append(files, os.NewFile(uintptr(fd), "awg-udp"))
		}
	}
	got, err := strconv.Atoi(string(data[:n]))
	if err != nil || flags&(syscall.MSG_CTRUNC|syscall.MSG_TRUNC) != 0 ||
		got < 0 || got > 65535 || (port != 0 && got != port) ||
		(op != "ping" && got == 0) || (op == "open" && len(files) == 0) ||
		(op != "open" && len(files) != 0) || len(files) > 2 {
		closeFiles(files)
		return 0, nil, fmt.Errorf("UDP port %d is unavailable", port)
	}
	return got, files, nil
}

func closeFiles(files []*os.File) {
	for _, f := range files {
		f.Close()
	}
}

func Check(path string) error {
	_, _, err := request(path, "ping", 0)
	return err
}

func Reserve(path string, port int) (int, error) {
	p, _, err := request(path, "reserve", port)
	return p, err
}

// Probe checks an archive preview without leaving a port open.
func Probe(path string, port int) error {
	_, _, err := request(path, "probe", port)
	return err
}

// Open returns IPv4, plus IPv6 if supported by the host.
func Open(path string, port int) ([]*net.UDPConn, error) {
	_, files, err := request(path, "open", port)
	if err != nil {
		return nil, err
	}
	defer closeFiles(files)
	var sockets []*net.UDPConn
	for _, f := range files {
		packet, err := net.FilePacketConn(f)
		if err == nil {
			if udp, ok := packet.(*net.UDPConn); ok && udp.LocalAddr().(*net.UDPAddr).Port == port {
				sockets = append(sockets, udp)
				continue
			}
			packet.Close()
			err = errors.New("unexpected UDP socket")
		}
		for _, s := range sockets {
			s.Close()
		}
		return nil, err
	}
	return sockets, nil
}
