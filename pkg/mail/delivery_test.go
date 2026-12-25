package mail

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"io"
	"math/big"
	"mime"
	"mime/multipart"
	"net"
	netmail "net/mail"
	"net/textproto"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMIMEAndBackendIsolation(t *testing.T) {
	message := Message{From: "Sender <sender@example.com>", To: []string{"to@example.com"}, Cc: []string{"cc@example.com"}, Bcc: []string{"hidden@example.com"}, ReplyTo: []string{"reply@example.com"}, Subject: "Green ✓", Text: "Hello ✓", HTML: "<p>Hello ✓</p>", Attachments: []Attachment{{Filename: "report.txt", ContentType: "text/plain", Data: []byte("private attachment")}}, Headers: map[string]string{"X-App": "example"}}
	data, err := message.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := netmail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "hidden@example.com") || parsed.Header.Get("Bcc") != "" {
		t.Fatal("Bcc leaked")
	}
	kind, params, err := mime.ParseMediaType(parsed.Header.Get("Content-Type"))
	if err != nil || kind != "multipart/mixed" {
		t.Fatal(kind, err)
	}
	reader := multipart.NewReader(parsed.Body, params["boundary"])
	first, err := reader.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	kind, params, err = mime.ParseMediaType(first.Header.Get("Content-Type"))
	if err != nil || kind != "multipart/alternative" {
		t.Fatal(kind, err)
	}
	alternatives := multipart.NewReader(first, params["boundary"])
	for _, want := range []string{message.Text, message.HTML} {
		part, err := alternatives.NextPart()
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(part)
		if string(body) != want {
			t.Fatalf("body %q", body)
		}
	}
	attachment, err := reader.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, attachment))
	if err != nil || string(decoded) != "private attachment" {
		t.Fatal(string(decoded), err)
	}
	capture := new(Capture)
	if err := capture.Send(t.Context(), message); err != nil {
		t.Fatal(err)
	}
	message.Attachments[0].Data[0] = 'X'
	message.Headers["X-App"] = "mutated"
	captured := capture.Messages()
	if captured[0].Attachments[0].Data[0] != 'p' || captured[0].Headers["X-App"] != "example" {
		t.Fatal("capture shares input")
	}
	captured[0].Attachments[0].Data[0] = 'X'
	if capture.Messages()[0].Attachments[0].Data[0] != 'p' {
		t.Fatal("capture shares output")
	}
	directory := t.TempDir()
	if err := (File{Directory: directory}).Send(t.Context(), message); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(directory)
	if len(entries) != 1 {
		t.Fatal(entries)
	}
	info, _ := entries[0].Info()
	if info.Mode().Perm() != 0600 {
		t.Fatal(info.Mode())
	}
	for _, invalid := range []Message{{From: "a@example.com", To: []string{"b@example.com"}, Text: "Body", Headers: map[string]string{"Bcc": "hidden@example.com"}}, {From: "a@example.com", To: []string{"b@example.com"}, Text: "Body", Headers: map[string]string{"X-Header": "injected\r\nBcc: x"}}} {
		if err := invalid.Validate(); err == nil {
			t.Fatal("unsafe headers accepted")
		}
	}
}

type smtpFixture struct {
	address     string
	roots       *x509.CertPool
	mu          sync.Mutex
	recipients  []string
	messages    [][]byte
	connections int
	tlsStates   []tls.ConnectionState
}

func testSMTP(t *testing.T, mode string, reject int) *smtpFixture {
	t.Helper()
	return testSMTPWithTLS(t, mode, reject, nil)
}

func testSMTPWithTLS(t *testing.T, mode string, reject int, configure func(*tls.Config)) *smtpFixture {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	config := &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS13}
	if configure != nil {
		configure(config)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fixture := &smtpFixture{address: listener.Addr().String(), roots: roots}
	done := make(chan struct{})
	var active sync.WaitGroup
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			active.Add(1)
			go func() {
				defer active.Done()
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
				fixture.mu.Lock()
				fixture.connections++
				fixture.mu.Unlock()
				if mode == "tls" {
					secured := tls.Server(conn, config)
					if err := secured.Handshake(); err != nil {
						return
					}
					fixture.mu.Lock()
					fixture.tlsStates = append(fixture.tlsStates, secured.ConnectionState())
					fixture.mu.Unlock()
					conn = secured
				}
				writer := bufio.NewWriter(conn)
				reader := textproto.NewReader(bufio.NewReader(conn))
				reply := func(value string) { _, _ = writer.WriteString(value + "\r\n"); _ = writer.Flush() }
				reply("220 localhost SMTP")
				secure := mode == "tls"
				for {
					line, err := reader.ReadLine()
					if err != nil {
						return
					}
					command, argument, _ := strings.Cut(line, " ")
					switch command {
					case "EHLO":
						reply("250-localhost")
						if mode == "starttls" && !secure {
							reply("250-STARTTLS")
						}
						reply("250 AUTH PLAIN")
					case "HELO":
						reply("250 localhost")
					case "STARTTLS":
						reply("220 start TLS")
						secured := tls.Server(conn, config)
						if err := secured.Handshake(); err != nil {
							return
						}
						fixture.mu.Lock()
						fixture.tlsStates = append(fixture.tlsStates, secured.ConnectionState())
						fixture.mu.Unlock()
						conn = secured
						writer = bufio.NewWriter(conn)
						reader = textproto.NewReader(bufio.NewReader(conn))
						secure = true
					case "AUTH":
						if !secure {
							reply("535 TLS required")
						} else {
							reply("235 authenticated")
						}
					case "MAIL":
						fixture.mu.Lock()
						count := len(fixture.messages)
						fixture.mu.Unlock()
						if reject > 0 && count >= reject {
							reply("550 rejected")
						} else {
							reply("250 accepted")
						}
					case "RCPT":
						fixture.mu.Lock()
						fixture.recipients = append(fixture.recipients, argument)
						fixture.mu.Unlock()
						reply("250 accepted")
					case "DATA":
						reply("354 send data")
						body, err := reader.ReadDotBytes()
						if err != nil {
							return
						}
						fixture.mu.Lock()
						fixture.messages = append(fixture.messages, body)
						fixture.mu.Unlock()
						reply("250 queued")
					case "QUIT":
						reply("221 bye")
						return
					default:
						reply("250 OK")
					}
				}
			}()
		}
	}()
	t.Cleanup(func() { _ = listener.Close(); <-done; active.Wait() })
	return fixture
}
func TestSMTPModesBatchAndFailure(t *testing.T) {
	message := Message{From: "a@example.com", To: []string{"b@example.com"}, Bcc: []string{"private@example.com"}, Subject: "Hello", Text: "Body"}
	for _, mode := range []string{"starttls", "tls", "plain"} {
		t.Run(mode, func(t *testing.T) {
			fixture := testSMTP(t, mode, 0)
			transport := SMTP{Address: fixture.address, Encryption: mode, TLSConfig: &tls.Config{RootCAs: fixture.roots}}
			if mode != "plain" {
				transport.Username = "user"
				transport.Password = "password"
			}
			sent, err := (Sender{transport}).SendMany(t.Context(), []Message{message, message})
			if err != nil || sent != 2 {
				t.Fatal(sent, err)
			}
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if fixture.connections != 1 || len(fixture.messages) != 2 || len(fixture.recipients) != 4 {
				t.Fatal(fixture.connections, len(fixture.messages), fixture.recipients)
			}
			if bytes.Contains(fixture.messages[0], []byte("private@example.com")) {
				t.Fatal("BCC exposed")
			}
			if mode != "plain" {
				if len(fixture.tlsStates) != 1 {
					t.Fatalf("expected 1 TLS handshake, got %d", len(fixture.tlsStates))
				}
				state := fixture.tlsStates[0]
				if state.Version != tls.VersionTLS13 {
					t.Fatalf("TLS version = %#x, want TLS 1.3 (%#x)", state.Version, tls.VersionTLS13)
				}
				hybridCurves := []tls.CurveID{tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024}
				if !slices.Contains(hybridCurves, state.CurveID) {
					t.Fatalf("TLS CurveID = %v, want hybrid ML-KEM key exchange", state.CurveID)
				}
			}
		})
	}
	fixture := testSMTP(t, "plain", 1)
	sent, err := (SMTP{Address: fixture.address, Encryption: "plain"}).SendMany(t.Context(), []Message{message, message})
	if err == nil || sent != 1 {
		t.Fatal(sent, err)
	}
	fixture2 := testSMTP(t, "plain", 0)
	if err := (SMTP{Address: fixture2.address}).Send(t.Context(), message); err == nil {
		t.Fatal("downgraded without STARTTLS")
	}
	if err := (SMTP{Address: fixture2.address, Encryption: "plain", Username: "secret"}).Send(t.Context(), message); err == nil {
		t.Fatal("plaintext auth accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := (SMTP{Address: fixture.address}).Send(ctx, message); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestSMTPCancelWhileWaitingForGreeting(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			accepted <- conn
		}
	}()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- (SMTP{Address: listener.Addr().String()}).Send(ctx, Message{From: "a@example.com", To: []string{"b@example.com"}, Text: "body"})
	}()
	conn := <-accepted
	defer conn.Close()
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SMTP ignored cancellation")
	}
}

func TestSMTPTLSHardening(t *testing.T) {
	message := Message{From: "a@example.com", To: []string{"b@example.com"}, Subject: "PQ", Text: "Body"}
	for _, mode := range []string{"starttls", "tls"} {
		t.Run(mode+"/default_rejects_tls12_only_server", func(t *testing.T) {
			fixture := testSMTPWithTLS(t, mode, 0, func(c *tls.Config) {
				c.MinVersion = tls.VersionTLS12
				c.MaxVersion = tls.VersionTLS12
			})
			transport := SMTP{Address: fixture.address, Encryption: mode, TLSConfig: &tls.Config{RootCAs: fixture.roots}}
			if err := transport.Send(t.Context(), message); err == nil {
				t.Fatal("default SMTP connected to TLS 1.2-only server")
			}
			// Anything below TLS 1.2 is clamped to TLS 1.3 and also rejected.
			clamped := SMTP{Address: fixture.address, Encryption: mode, TLSConfig: &tls.Config{RootCAs: fixture.roots, MinVersion: tls.VersionTLS10}}
			if err := clamped.Send(t.Context(), message); err == nil {
				t.Fatal("SMTP with MinVersion below TLS 1.2 connected to TLS 1.2-only server")
			}
		})

		t.Run(mode+"/explicit_tls12_uses_256bit_aead", func(t *testing.T) {
			fixture := testSMTPWithTLS(t, mode, 0, func(c *tls.Config) {
				c.MinVersion = tls.VersionTLS12
				c.MaxVersion = tls.VersionTLS12
			})
			transport := SMTP{
				Address:    fixture.address,
				Encryption: mode,
				TLSConfig:  &tls.Config{RootCAs: fixture.roots, MinVersion: tls.VersionTLS12},
			}
			if err := transport.Send(t.Context(), message); err != nil {
				t.Fatalf("explicit TLS 1.2 opt-in failed: %v", err)
			}
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if len(fixture.tlsStates) != 1 {
				t.Fatalf("expected 1 TLS handshake, got %d", len(fixture.tlsStates))
			}
			state := fixture.tlsStates[0]
			if state.Version != tls.VersionTLS12 {
				t.Fatalf("TLS version = %#x, want TLS 1.2 (%#x)", state.Version, tls.VersionTLS12)
			}
			if !slices.Contains(tls12CipherSuites, state.CipherSuite) {
				t.Fatalf("TLS 1.2 cipher suite %s (%#x) is not an allowed 256-bit AEAD suite", tls.CipherSuiteName(state.CipherSuite), state.CipherSuite)
			}
		})

		t.Run(mode+"/explicit_tls12_rejects_aes128_only_server", func(t *testing.T) {
			fixture := testSMTPWithTLS(t, mode, 0, func(c *tls.Config) {
				c.MinVersion = tls.VersionTLS12
				c.MaxVersion = tls.VersionTLS12
				c.CipherSuites = []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256}
			})
			transport := SMTP{
				Address:    fixture.address,
				Encryption: mode,
				TLSConfig:  &tls.Config{RootCAs: fixture.roots, MinVersion: tls.VersionTLS12},
			}
			if err := transport.Send(t.Context(), message); err == nil {
				t.Fatal("explicit TLS 1.2 opt-in accepted AES-128-only server")
			}
		})
	}
}
