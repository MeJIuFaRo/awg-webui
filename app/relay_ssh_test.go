package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	testRelayArgs   = "apply 0123456789abcdef0123456789abcdef 51820 192.0.2.1 51821"
	testRelayScript = "#!/bin/sh\nprintf 'active\\n'\n"
	testRelayPass   = "fixture $'| password"
)

func testRelayKey(t *testing.T, passphrase string) (ssh.PublicKey, relayCredentials) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	var block *pem.Block
	if passphrase == "" {
		block, err = ssh.MarshalPrivateKey(priv, "")
	} else {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(priv, "", []byte(passphrase))
	}
	if err != nil {
		t.Fatal(err)
	}
	return key, relayCredentials{Auth: "key", PrivateKey: string(pem.EncodeToMemory(block)), Passphrase: passphrase}
}

// Each fixture accepts one connection. It checks the SSH protocol and never
// invokes a local shell, sudo or the supplied script.
type relaySSHFixture struct {
	address, pin string
	auth         atomic.Int32
	done         chan struct{}
}

func newRelaySSHFixture(t *testing.T, userKey ssh.PublicKey, exec func(ssh.Channel, string) uint32) *relaySSHFixture {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	host, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	otherKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	other, err := ssh.NewSignerFromKey(otherKey)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &relaySSHFixture{address: ln.Addr().String(), pin: ssh.FingerprintSHA256(host.PublicKey()), done: make(chan struct{})}
	cfg := &ssh.ServerConfig{
		AuthLogCallback: func(ssh.ConnMetadata, string, error) { f.auth.Add(1) },
		PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			if userKey == nil && string(password) == testRelayPass {
				return nil, nil
			}
			return nil, errors.New("denied")
		},
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if userKey != nil && ssh.FingerprintSHA256(key) == ssh.FingerprintSHA256(userKey) {
				return nil, nil
			}
			return nil, errors.New("denied")
		},
	}
	cfg.AddHostKey(other) // Both the probe and login must prefer Ed25519.
	cfg.AddHostKey(host)
	t.Cleanup(func() {
		_ = ln.Close()
		<-f.done
	})
	go func() {
		defer close(f.done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		server, channels, requests, err := ssh.NewServerConn(conn, cfg)
		if err != nil {
			return // Expected for fingerprint probes and auth failures.
		}
		defer server.Close()
		go ssh.DiscardRequests(requests)
		incoming, ok := <-channels
		if !ok || incoming.ChannelType() != "session" || exec == nil {
			t.Error("unexpected SSH session")
			return
		}
		ch, reqs, err := incoming.Accept()
		if err != nil {
			t.Error(err)
			return
		}
		defer ch.Close()
		req, ok := <-reqs
		var payload struct{ Command string }
		if !ok || req.Type != "exec" || ssh.Unmarshal(req.Payload, &payload) != nil {
			t.Error("expected a single exec request without a PTY or environment")
			return
		}
		if err := req.Reply(true, nil); err != nil {
			t.Error(err)
			return
		}
		code := exec(ch, payload.Command)
		_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{code}))
	}()
	return f
}

func TestRelaySSHHostKeyBeforeAuthentication(t *testing.T) {
	pub, key := testRelayKey(t, "")
	for _, mode := range []string{"probe", "password", "key"} {
		t.Run(mode, func(t *testing.T) {
			f := newRelaySSHFixture(t, pub, nil)
			if mode == "probe" {
				pin, err := relayFingerprint(t.Context(), f.address)
				if err != nil || pin != f.pin {
					t.Fatalf("unexpected host fingerprint, error %v", err)
				}
			} else {
				creds := relayCredentials{Auth: "password", Password: testRelayPass}
				if mode == "key" {
					creds = key
				}
				_, err := runRelaySSH(t.Context(), f.address, "root", ssh.FingerprintSHA256(pub), creds, testRelayArgs, []byte(testRelayScript))
				if err == nil || err.Error() != "relay_host_key_changed" {
					t.Fatalf("expected host key mismatch, got %v", err)
				}
			}
			<-f.done
			if f.auth.Load() != 0 {
				t.Fatal("authentication started before host approval")
			}
		})
	}
}

func TestRelaySSHLogin(t *testing.T) {
	for _, mode := range []string{"password", "key", "encrypted"} {
		t.Run(mode, func(t *testing.T) {
			var pub ssh.PublicKey
			creds := relayCredentials{Auth: "password", Password: testRelayPass}
			if mode != "password" {
				passphrase := ""
				if mode == "encrypted" {
					passphrase = "fixture passphrase"
				}
				pub, creds = testRelayKey(t, passphrase)
			}
			f := newRelaySSHFixture(t, pub, func(ch ssh.Channel, cmd string) uint32 {
				input, err := io.ReadAll(ch)
				if cmd != "/bin/sh -s -- "+testRelayArgs || err != nil || string(input) != testRelayScript {
					t.Error("unexpected command or stdin")
				}
				_, _ = io.WriteString(ch.Stderr(), "ignore this diagnostic")
				_, _ = io.WriteString(ch, "active\n")
				return 0
			})
			status, err := runRelaySSH(t.Context(), f.address, "root", f.pin, creds, testRelayArgs, []byte(testRelayScript))
			if err != nil || status != "active" {
				t.Fatalf("login did not return active, error %v", err)
			}
		})
	}
}

func TestRelaySSHSudo(t *testing.T) {
	for _, tt := range []struct {
		name, sudoPassword, wantPassword string
		reject                           bool
	}{
		{name: "NOPASSWD", sudoPassword: "unused"},
		{name: "password fallback", wantPassword: testRelayPass},
		{name: "explicit password", sudoPassword: "other $'|", wantPassword: "other $'|"},
		{name: "password rejected", wantPassword: testRelayPass, reject: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRelaySSHFixture(t, nil, func(ch ssh.Channel, cmd string) uint32 {
				if !strings.HasPrefix(cmd, "sudo -k -S -p ") || !strings.HasSuffix(cmd, " "+testRelayArgs) ||
					!strings.Contains(cmd, relaySudoPrompt) || !strings.Contains(cmd, relaySudoReady) ||
					strings.Contains(cmd, testRelayPass) || (tt.sudoPassword != "" && strings.Contains(cmd, tt.sudoPassword)) {
					t.Error("unsafe sudo command")
				}
				r := bufio.NewReader(ch)
				_, _ = io.WriteString(ch.Stderr(), "+ "+cmd+"\n")
				if tt.wantPassword != "" {
					_, _ = io.WriteString(ch.Stderr(), "sudo notice\n"+relaySudoPrompt[:4])
					_, _ = io.WriteString(ch.Stderr(), relaySudoPrompt[4:])
					password, err := r.ReadString('\n')
					if err != nil || password != tt.wantPassword+"\n" {
						t.Error("incorrect sudo password response")
					}
				}
				if tt.reject {
					_, _ = io.WriteString(ch.Stderr(), "denied\n"+relaySudoPrompt)
					if input, _ := io.ReadAll(r); len(input) != 0 {
						t.Error("sent more input after sudo password rejection")
					}
					return 1
				}
				_, _ = io.WriteString(ch.Stderr(), relaySudoReady)
				input, err := io.ReadAll(r)
				if err != nil || string(input) != relaySudoHeader+"\n"+testRelayScript {
					t.Error("script and sudo password were mixed")
				}
				_, _ = io.WriteString(ch, "port_busy\n")
				return 1
			})
			creds := relayCredentials{Auth: "password", Password: testRelayPass, SudoPassword: tt.sudoPassword}
			status, err := runRelaySSH(t.Context(), f.address, "operator", f.pin, creds, testRelayArgs, []byte(testRelayScript))
			if tt.reject {
				if err == nil || err.Error() != "relay_sudo" || status != "" {
					t.Fatal("expected sanitized sudo error")
				}
			} else if err != nil || status != "port_busy" {
				t.Fatalf("expected controlled nonzero status, error %v", err)
			}
		})
	}
}

func TestRelaySSHFailures(t *testing.T) {
	for _, tt := range []struct {
		name, output, want string
	}{
		{"auth", "", "relay_ssh_auth"},
		{"multiline", "active\nprivate detail", "relay_remote_error"},
		{"oversize", strings.Repeat("x", 1<<18), "relay_remote_error"},
		{"unexpected", "active $!", "relay_remote_error"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRelaySSHFixture(t, nil, func(ch ssh.Channel, _ string) uint32 {
				_, _ = io.Copy(io.Discard, ch)
				_, _ = io.WriteString(ch, tt.output)
				return 1
			})
			creds := relayCredentials{Auth: "password", Password: testRelayPass}
			if tt.name == "auth" {
				creds.Password = "wrong"
			}
			got, err := runRelaySSH(t.Context(), f.address, "root", f.pin, creds, testRelayArgs, []byte(testRelayScript))
			if got != "" || err == nil || err.Error() != tt.want {
				t.Fatalf("expected only %s", tt.want)
			}
		})
	}
}

func TestRelaySSHInvalidInputs(t *testing.T) {
	_, key := testRelayKey(t, "correct")
	key.Passphrase = "wrong"
	for _, tt := range []struct {
		creds relayCredentials
		user  string
		want  string
	}{
		{relayCredentials{}, "root", "relay_invalid_credentials"},
		{relayCredentials{Auth: "key", PrivateKey: "bad"}, "root", "relay_invalid_key"},
		{key, "root", "relay_invalid_key"},
		{relayCredentials{Auth: "password", Password: "pw", SudoPassword: "pw"}, "root", "relay_invalid_credentials"},
		{relayCredentials{Auth: "password", Password: "pw\nextra"}, "operator", "relay_invalid_credentials"},
		{relayCredentials{Auth: "password", Password: "pw", PrivateKey: "key"}, "root", "relay_invalid_credentials"},
	} {
		_, err := runRelaySSH(t.Context(), "127.0.0.1:0", tt.user, "pin", tt.creds, testRelayArgs, []byte(testRelayScript))
		if err == nil || err.Error() != tt.want {
			t.Errorf("expected %s, got %v", tt.want, err)
		}
	}
	creds := relayCredentials{Auth: "password", Password: testRelayPass}
	for _, args := range []string{testRelayArgs + "; id", testRelayArgs + "\n", "run " + testRelayArgs} {
		_, err := runRelaySSH(t.Context(), "127.0.0.1:0", "root", "pin", creds, args, []byte(testRelayScript))
		if err == nil || err.Error() != "relay_invalid_credentials" {
			t.Error("unsafe command arguments were accepted")
		}
	}
}

func TestRelaySSHUnavailableBeforeAuth(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		if c, err := ln.Accept(); err == nil {
			_ = c.Close()
		}
	}()
	creds := relayCredentials{Auth: "password", Password: testRelayPass}
	_, err = runRelaySSH(t.Context(), ln.Addr().String(), "root", "pin", creds, testRelayArgs, []byte(testRelayScript))
	if err == nil || err.Error() != "relay_ssh_unreachable" {
		t.Fatalf("expected a connection error, got %v", err)
	}
}

func TestRelaySSHHandshakeTimeout(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := relayFingerprint(ctx, ln.Addr().String()); err == nil || err.Error() != "relay_ssh_timeout" {
		t.Fatalf("expected handshake timeout, got %v", err)
	}
}
