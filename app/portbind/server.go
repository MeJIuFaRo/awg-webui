package portbind

import (
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"os"
	"strconv"
	"syscall"
	"time"
)

const first = 30000
const count = 20000

func bind(port int) ([]*os.File, error) {
	var files []*os.File
	for _, network := range []string{"udp4", "udp6"} {
		s, err := net.ListenUDP(network, &net.UDPAddr{Port: port})
		if err != nil {
			if network == "udp6" && (errors.Is(err, syscall.EAFNOSUPPORT) || errors.Is(err, syscall.EADDRNOTAVAIL)) {
				break
			}
			closeFiles(files)
			return nil, err
		}
		if err = configure(s, network); err != nil {
			s.Close()
			closeFiles(files)
			return nil, err
		}
		f, err := s.File()
		s.Close()
		if err != nil {
			closeFiles(files)
			return nil, err
		}
		files = append(files, f)
	}
	return files, nil
}

// AmneziaWG reads packet info to reply from the address the client contacted.
func configure(s *net.UDPConn, network string) error {
	raw, err := s.SyscallConn()
	if err != nil {
		return err
	}
	var optionErr error
	if err := raw.Control(func(fd uintptr) {
		if network == "udp4" {
			optionErr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_PKTINFO, 1)
		} else {
			optionErr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IPV6, syscall.IPV6_RECVPKTINFO, 1)
		}
	}); err != nil {
		return err
	}
	_ = s.SetReadBuffer(7 << 20)
	_ = s.SetWriteBuffer(7 << 20)
	return optionErr
}

// Start at a random offset. The stride is coprime to 20000, so every
// candidate can be tried once, even on a host with very few free ports.
func choose() (int, []*os.File, error) {
	start, err := rand.Int(rand.Reader, big.NewInt(count))
	if err != nil {
		return 0, nil, err
	}
	step, err := rand.Int(rand.Reader, big.NewInt(count/10))
	if err != nil {
		return 0, nil, err
	}
	for i := 0; i < count; i++ {
		port := first + (int(start.Int64())+i*(10*int(step.Int64())+1))%count
		files, err := bind(port)
		if errors.Is(err, syscall.EADDRINUSE) {
			continue
		}
		return port, files, err
	}
	return 0, nil, errors.New("no available UDP port in 30000–49999")
}

// Only one agent has the socket volume. A reservation is held across
// validation and activation, then ownership passes to the VPN process.
type broker struct {
	fixed   int
	port    int
	files   []*os.File
	expires time.Time
}

func (b *broker) clear() {
	closeFiles(b.files)
	b.files = nil
	b.port = 0
}

func (b *broker) handle(c *net.UnixConn) error {
	defer c.Close()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	var msg [48]byte
	n, err := c.Read(msg[:])
	if err != nil {
		return err
	}
	var op string
	var p int
	if _, err := fmt.Sscanf(string(msg[:n]), "%s %d", &op, &p); err != nil {
		return err
	}
	if op == "ping" {
		_, err = c.Write([]byte("0"))
		return err
	}
	// A persisted port can be below 1024 after an explicit AWG_PORT is
	// cleared. The agent checks archive port changes before making requests.
	if (op != "reserve" && op != "open" && op != "probe") || p < 0 || p > 65535 || p == 1053 ||
		(b.fixed != 0 && p != b.fixed) ||
		(p == 0 && op != "reserve") {
		_, err = c.Write([]byte("invalid"))
		return err
	}
	if op == "probe" {
		files, err := bind(p)
		if err != nil {
			_, err = c.Write([]byte("busy"))
			return err
		}
		closeFiles(files)
		_, err = c.Write([]byte(strconv.Itoa(p)))
		return err
	}
	if b.port != p || b.files == nil {
		b.clear()
		if p == 0 {
			p, b.files, err = choose()
		} else {
			b.files, err = bind(p)
		}
		if err != nil {
			c.Write([]byte("busy"))
			return fmt.Errorf("UDP %d: %w", p, err)
		}
		b.port = p
	}
	if op == "reserve" {
		b.expires = time.Now().Add(30 * time.Second)
		_, err = c.Write([]byte(strconv.Itoa(p)))
		return err
	}
	defer b.clear()
	var rights []int
	for _, f := range b.files {
		rights = append(rights, int(f.Fd()))
	}
	_, _, err = c.WriteMsgUnix([]byte(strconv.Itoa(p)), syscall.UnixRights(rights...), nil)
	return err
}

func Serve(path string, fixed int) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	l, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: path, Net: "unixpacket"})
	if err != nil {
		return err
	}
	defer l.Close()
	if err := os.Chmod(path, 0600); err != nil {
		return err
	}
	return serve(l, fixed)
}

func serve(l *net.UnixListener, fixed int) error {
	b := broker{fixed: fixed}
	defer b.clear()
	for {
		if b.files == nil {
			l.SetDeadline(time.Time{})
		} else {
			l.SetDeadline(b.expires)
		}
		c, err := l.AcceptUnix()
		if errors.Is(err, os.ErrDeadlineExceeded) {
			b.clear()
			continue
		}
		if err != nil {
			return err
		}
		if err := b.handle(c); err != nil {
			log.Print("UDP socket request: ", err)
		}
	}
}
