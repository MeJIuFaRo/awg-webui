package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
)

// Credentials belong only to the current request. Never include these in
// relay records, command strings, logs or error messages.
type relayCredentials struct {
	Auth         string `json:"auth"`
	Password     string `json:"password"`
	PrivateKey   string `json:"privateKey"`
	Passphrase   string `json:"passphrase"`
	SudoPassword string `json:"sudoPassword"`
}

func (c relayCredentials) login(username string) (ssh.AuthMethod, string, error) {
	invalid := errors.New("relay_invalid_credentials")
	if username == "" || (username == "root" && c.SudoPassword != "") {
		return nil, "", invalid
	}
	sudo := c.SudoPassword
	if username != "root" && sudo == "" && c.Auth == "password" {
		sudo = c.Password
	}
	// sudo -S expects exactly one bounded line.
	if len(sudo) > 255 || strings.ContainsAny(sudo, "\r\n\x00") {
		return nil, "", invalid
	}
	switch c.Auth {
	case "password":
		if c.Password == "" || c.PrivateKey != "" || c.Passphrase != "" {
			return nil, "", invalid
		}
		return ssh.Password(c.Password), sudo, nil
	case "key":
		if c.PrivateKey == "" || c.Password != "" {
			return nil, "", invalid
		}
		var signer ssh.Signer
		var err error
		if c.Passphrase == "" {
			signer, err = ssh.ParsePrivateKey([]byte(c.PrivateKey))
		} else {
			signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(c.PrivateKey), []byte(c.Passphrase))
		}
		if err != nil {
			return nil, "", errors.New("relay_invalid_key")
		}
		return ssh.PublicKeys(signer), sudo, nil
	default:
		return nil, "", invalid
	}
}

func relaySSHError(ctx context.Context, err error, code string) error {
	var netErr net.Error
	if ctx.Err() != nil || (errors.As(err, &netErr) && netErr.Timeout()) {
		return errors.New("relay_ssh_timeout")
	}
	return errors.New(code)
}

// The caller bounds the entire operation and cancels its context on return.
// Closing the socket interrupts both the SSH handshake and a blocked command.
func dialRelaySSH(ctx context.Context, address string, cfg *ssh.ClientConfig) (*ssh.Client, error) {
	d := net.Dialer{Timeout: 8 * time.Second}
	conn, err := d.DialContext(ctx, "tcp4", address)
	if err != nil {
		return nil, err
	}
	context.AfterFunc(ctx, func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		return nil, err
	}
	// Use the same preference for probes and logins. Retain the library's
	// supported fallbacks (including RSA SHA-2 and ECDSA), excluding legacy SHA-1.
	cfg.HostKeyAlgorithms = []string{ssh.KeyAlgoED25519}
	for _, algo := range ssh.SupportedAlgorithms().HostKeys {
		if algo != ssh.KeyAlgoED25519 {
			cfg.HostKeyAlgorithms = append(cfg.HostKeyAlgorithms, algo)
		}
	}
	c, channels, requests, err := ssh.NewClientConn(conn, address, cfg)
	if err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		_ = c.Close()
		return nil, err
	}
	return ssh.NewClient(c, channels, requests), nil
}

// The callback runs on the SSH key exchange goroutine, including on rekey.
// An empty expected fingerprint always aborts before the first auth request.
type relayHostKey struct {
	expected string
	seen     atomic.Pointer[string]
}

func (k *relayHostKey) check(_ string, _ net.Addr, key ssh.PublicKey) error {
	pin := ssh.FingerprintSHA256(key)
	k.seen.Store(&pin)
	if pin != k.expected {
		return errors.New("relay_host_key_changed")
	}
	return nil
}

func relayFingerprint(ctx context.Context, address string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var host relayHostKey
	_, err := dialRelaySSH(ctx, address, &ssh.ClientConfig{HostKeyCallback: host.check})
	if pin := host.seen.Load(); pin != nil {
		return *pin, nil
	}
	return "", relaySSHError(ctx, err, "relay_ssh_unreachable")
}

const (
	relaySudoPrompt = "[awg-relay-password]"
	relaySudoReady  = "[awg-relay-ready]"
	relaySudoHeader = "#awg-relay-script"
	// Even a spurious prompt (e.g. a login shell tracing commands) must never
	// let the first line of stdin become executable shell input.
	relaySudoCmd = "sudo -k -S -p '" + relaySudoPrompt + "' -- /bin/sh -c '" +
		"printf \"" + relaySudoReady + "\" >&2; " +
		"IFS= read -r header && [ \"$header\" = \"" + relaySudoHeader + "\" ] || exit 1; " +
		"exec /bin/sh -s -- \"$@\"' relay "
)

// sudo prompts on stderr without a newline. Wait for the privileged shell
// before streaming any code, including when sudo doesn't need a password.
func awaitRelaySudo(stderr io.Reader, stdin io.Writer, password string) error {
	r := bufio.NewReader(io.LimitReader(stderr, 8192))
	for {
		line, err := r.ReadSlice(']')
		if err != nil {
			return err
		}
		switch string(line[bytes.LastIndexByte(line, '\n')+1:]) {
		case relaySudoReady:
			_, err := io.WriteString(stdin, relaySudoHeader+"\n")
			return err
		case relaySudoPrompt:
			if password == "" {
				return errors.New("relay_sudo")
			}
			if _, err := io.WriteString(stdin, password+"\n"); err != nil {
				return err
			}
			password = "" // Never retry or feed the script to a second prompt.
		}
	}
}

// Drain all stdout without buffering unbounded or multi-line diagnostics.
type relaySSHOutput struct{ data []byte }

func (o *relaySSHOutput) Write(p []byte) (int, error) {
	o.data = append(o.data, p[:min(len(p), 67-len(o.data))]...)
	return len(p), nil
}

var (
	relaySSHStatus = regexp.MustCompile(`^([A-Za-z_]{1,64}|(in)?active:[34][0-9]{4})\r?\n?$`)
	// The caller validates the values. Keep shell syntax out at the exec boundary too.
	relaySSHArgs = regexp.MustCompile(`^(apply|check|remove) [0-9a-f]{32} (auto|[0-9]{1,5}) ([0-9]{1,3}\.){3}[0-9]{1,3} [0-9]{1,5}( [0-9]{1,5}(,[0-9]{1,5}){0,30})?$`)
)

func runRelaySSH(ctx context.Context, address, username, fingerprint string, creds relayCredentials, args string, script []byte) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if fingerprint == "" || !relaySSHArgs.MatchString(args) || len(script) == 0 {
		return "", errors.New("relay_invalid_credentials")
	}
	auth, password, err := creds.login(username)
	if err != nil {
		return "", err
	}
	host := relayHostKey{expected: fingerprint}
	client, err := dialRelaySSH(ctx, address, &ssh.ClientConfig{
		User:            username,
		Auth:            []ssh.AuthMethod{auth},
		HostKeyCallback: host.check,
	})
	if err != nil {
		pin := host.seen.Load()
		if pin == nil {
			return "", relaySSHError(ctx, err, "relay_ssh_unreachable")
		}
		if *pin != fingerprint {
			return "", errors.New("relay_host_key_changed")
		}
		return "", relaySSHError(ctx, err, "relay_ssh_auth")
	}
	defer client.Close()
	s, err := client.NewSession()
	if err != nil {
		return "", relaySSHError(ctx, err, "relay_remote_error")
	}
	defer s.Close()
	var out relaySSHOutput
	s.Stdout = &out
	stdin, err := s.StdinPipe()
	if err != nil {
		return "", errors.New("relay_remote_error")
	}
	stderr, err := s.StderrPipe()
	if err != nil {
		return "", errors.New("relay_remote_error")
	}
	cmd := "/bin/sh -s -- "
	if username != "root" {
		cmd = relaySudoCmd
	}
	if err := s.Start(cmd + args); err != nil {
		return "", relaySSHError(ctx, err, "relay_remote_error")
	}
	if username != "root" {
		if err := awaitRelaySudo(stderr, stdin, password); err != nil {
			_ = stdin.Close()
			return "", relaySSHError(ctx, err, "relay_sudo")
		}
	}
	_, writeErr := stdin.Write(script)
	_ = stdin.Close()
	_, _ = io.Copy(io.Discard, stderr)
	err = s.Wait()
	var exit *ssh.ExitError
	if writeErr != nil || (err != nil && (!errors.As(err, &exit) || exit.Signal() != "")) || !relaySSHStatus.Match(out.data) {
		return "", relaySSHError(ctx, err, "relay_remote_error")
	}
	// The caller verifies the exact status against the embedded script's allowlist.
	return strings.TrimRight(string(out.data), "\r\n"), nil
}
