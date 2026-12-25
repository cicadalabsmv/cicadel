package mail

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"net"
	netmail "net/mail"
	"net/smtp"
	"sync"
	"time"
)

// SMTP reuses one connection per SendMany batch. Encryption defaults to starttls;
// tls supports implicit TLS. Plaintext is permitted only on loopback with an
// explicit "plain" setting. TLS defaults to TLS 1.3; callers that need a legacy
// TLS 1.2 relay may set TLSConfig.MinVersion to tls.VersionTLS12, which limits
// TLS 1.2 to 256-bit AEAD cipher suites when CipherSuites is unset. TLS
// certificate verification cannot be disabled.
type SMTP struct {
	Address, Username, Password string
	Encryption                  string
	Timeout                     time.Duration
	TLSConfig                   *tls.Config
}

var tls12CipherSuites = []uint16{
	tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
	tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
}

func (s SMTP) validateConfig() (host, mode string, tlsCfg *tls.Config, timeout time.Duration, err error) {
	host, _, err = net.SplitHostPort(s.Address)
	if err != nil || host == "" {
		return "", "", nil, 0, fmt.Errorf("SMTP address must be host:port")
	}
	if s.Username == "" && s.Password != "" {
		return "", "", nil, 0, fmt.Errorf("SMTP password requires a username")
	}
	mode = s.Encryption
	if mode == "" {
		mode = "starttls"
	}
	if mode != "starttls" && mode != "tls" && mode != "plain" {
		return "", "", nil, 0, fmt.Errorf("SMTP encryption must be starttls, tls or plain")
	}
	tlsCfg = &tls.Config{ServerName: host, MinVersion: tls.VersionTLS13}
	if s.TLSConfig != nil {
		tlsCfg = s.TLSConfig.Clone()
		if tlsCfg.InsecureSkipVerify {
			return "", "", nil, 0, fmt.Errorf("SMTP certificate verification is required")
		}
		if tlsCfg.ServerName == "" {
			tlsCfg.ServerName = host
		}
		if tlsCfg.MinVersion < tls.VersionTLS12 {
			tlsCfg.MinVersion = tls.VersionTLS13
		}
		if tlsCfg.MinVersion == tls.VersionTLS12 && len(tlsCfg.CipherSuites) == 0 {
			tlsCfg.CipherSuites = append([]uint16(nil), tls12CipherSuites...)
		}
	}
	timeout = s.Timeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	if timeout < 0 {
		return "", "", nil, 0, fmt.Errorf("SMTP timeout must be positive")
	}
	return host, mode, tlsCfg, timeout, nil
}

func (s SMTP) dial(ctx context.Context, host, mode string, tlsCfg *tls.Config) (*smtp.Client, net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", s.Address)
	if err != nil {
		return nil, nil, err
	}
	if mode == "plain" {
		tcp, ok := conn.RemoteAddr().(*net.TCPAddr)
		if !ok || !tcp.IP.IsLoopback() {
			_ = conn.Close()
			return nil, nil, fmt.Errorf("plaintext SMTP requires a loopback server")
		}
		if s.Username != "" || s.Password != "" {
			_ = conn.Close()
			return nil, nil, fmt.Errorf("plaintext SMTP cannot send credentials")
		}
	}
	rawConn := conn
	stopDial := context.AfterFunc(ctx, func() { _ = rawConn.Close() })
	defer stopDial()
	if deadline, ok := ctx.Deadline(); ok {
		if err = conn.SetDeadline(deadline); err != nil {
			_ = rawConn.Close()
			return nil, nil, err
		}
	}
	if mode == "tls" {
		secured := tls.Client(conn, tlsCfg)
		if err = secured.HandshakeContext(ctx); err != nil {
			_ = rawConn.Close()
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			return nil, nil, err
		}
		conn = secured
	}
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = rawConn.Close()
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, err
	}
	if mode == "starttls" {
		if err = client.StartTLS(tlsCfg); err != nil {
			_ = client.Close()
			_ = rawConn.Close()
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			return nil, nil, fmt.Errorf("SMTP STARTTLS: %w", err)
		}
	}
	if s.Username != "" {
		if err = client.Auth(smtp.PlainAuth("", s.Username, s.Password, host)); err != nil {
			_ = client.Close()
			_ = rawConn.Close()
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			return nil, nil, err
		}
	}
	return client, rawConn, nil
}

func sendParsedOverClient(client *smtp.Client, pm *parsedMessage) error {
	if err := client.Mail(pm.from.Address); err != nil {
		return err
	}
	for _, list := range [][]*netmail.Address{pm.to, pm.cc, pm.bcc} {
		for _, addr := range list {
			if err := client.Rcpt(addr.Address); err != nil {
				return err
			}
		}
	}
	writer, err := client.Data()
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(writer, 16<<10)
	if err := writeParsedMessage(bw, pm); err != nil {
		_ = writer.Close()
		return err
	}
	if err := bw.Flush(); err != nil {
		_ = writer.Close()
		return err
	}
	return writer.Close()
}

func (s SMTP) Send(ctx context.Context, m Message) error {
	_, err := s.SendMany(ctx, []Message{m})
	return err
}

func (s SMTP) SendMany(ctx context.Context, messages []Message) (sent int, err error) {
	if len(messages) == 0 {
		return 0, ctx.Err()
	}
	// Validate and parse all messages upfront (preserving fail-before-dial) without
	// materializing all serialized MIME payloads in memory at once.
	parsed := make([]*parsedMessage, len(messages))
	for i, m := range messages {
		pm, e := validateAndParse(m)
		if e != nil {
			return 0, e
		}
		parsed[i] = pm
	}
	host, mode, config, timeout, err := s.validateConfig()
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client, rawConn, err := s.dial(ctx, host, mode, config)
	if err != nil {
		return 0, err
	}
	stop := context.AfterFunc(ctx, func() { _ = rawConn.Close() })
	defer stop()
	defer func() {
		if ctx.Err() != nil && sent < len(messages) {
			err = ctx.Err()
		}
	}()
	defer rawConn.Close()
	defer client.Close()

	for _, pm := range parsed {
		if err = sendParsedOverClient(client, pm); err != nil {
			return sent, err
		}
		sent++
	}
	// DATA acceptance establishes delivery responsibility. A QUIT failure after
	// acceptance does not turn already accepted messages into retry candidates.
	_ = client.Quit()
	return sent, nil
}

// SMTPPoolOptions configures connection reuse for SMTPPool.
type SMTPPoolOptions struct {
	// MaxIdle caps idle authenticated SMTP connections kept open. Default: 4.
	MaxIdle int
	// IdleTimeout closes idle connections older than this duration. Default: 60s.
	IdleTimeout time.Duration
}

type pooledSMTPConn struct {
	client   *smtp.Client
	rawConn  net.Conn
	lastUsed time.Time
}

// SMTPPool reuses authenticated SMTP connections across sequential Send and
// SendMany calls, issuing RSET between deliveries and reconnecting on stale
// connections. Call Close when shutting down.
type SMTPPool struct {
	smtp        SMTP
	host, mode  string
	tlsCfg      *tls.Config
	timeout     time.Duration
	maxIdle     int
	idleTimeout time.Duration

	mu     sync.Mutex
	idle   []*pooledSMTPConn
	closed bool
}

// NewSMTPPool constructs a pooled Transport backed by s.
func NewSMTPPool(s SMTP, opts SMTPPoolOptions) (*SMTPPool, error) {
	host, mode, tlsCfg, timeout, err := s.validateConfig()
	if err != nil {
		return nil, err
	}
	maxIdle := opts.MaxIdle
	if maxIdle <= 0 {
		maxIdle = 4
	}
	idleTimeout := opts.IdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = 60 * time.Second
	}
	return &SMTPPool{
		smtp:        s,
		host:        host,
		mode:        mode,
		tlsCfg:      tlsCfg,
		timeout:     timeout,
		maxIdle:     maxIdle,
		idleTimeout: idleTimeout,
	}, nil
}

func (p *SMTPPool) acquire(ctx context.Context) (*pooledSMTPConn, bool, error) {
	now := time.Now()
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, false, fmt.Errorf("SMTP pool is closed")
	}
	for len(p.idle) > 0 {
		c := p.idle[len(p.idle)-1]
		p.idle = p.idle[:len(p.idle)-1]
		if now.Sub(c.lastUsed) <= p.idleTimeout {
			p.mu.Unlock()
			return c, true, nil
		}
		_ = c.client.Quit()
		_ = c.client.Close()
		_ = c.rawConn.Close()
	}
	p.mu.Unlock()
	client, rawConn, err := p.smtp.dial(ctx, p.host, p.mode, p.tlsCfg.Clone())
	if err != nil {
		return nil, false, err
	}
	return &pooledSMTPConn{client: client, rawConn: rawConn, lastUsed: now}, false, nil
}

func (p *SMTPPool) release(c *pooledSMTPConn) {
	_ = c.rawConn.SetDeadline(time.Time{})
	if err := c.client.Reset(); err != nil {
		_ = c.client.Close()
		_ = c.rawConn.Close()
		return
	}
	c.lastUsed = time.Now()
	p.mu.Lock()
	if p.closed || len(p.idle) >= p.maxIdle {
		p.mu.Unlock()
		_ = c.client.Quit()
		_ = c.client.Close()
		_ = c.rawConn.Close()
		return
	}
	p.idle = append(p.idle, c)
	p.mu.Unlock()
}

func (p *SMTPPool) discard(c *pooledSMTPConn) {
	_ = c.client.Close()
	_ = c.rawConn.Close()
}

// Send delivers a single message using a pooled SMTP connection.
func (p *SMTPPool) Send(ctx context.Context, m Message) error {
	_, err := p.SendMany(ctx, []Message{m})
	return err
}

// SendMany delivers messages using a pooled SMTP connection.
func (p *SMTPPool) SendMany(ctx context.Context, messages []Message) (sent int, err error) {
	if len(messages) == 0 {
		return 0, ctx.Err()
	}
	parsed := make([]*parsedMessage, len(messages))
	for i, m := range messages {
		pm, e := validateAndParse(m)
		if e != nil {
			return 0, e
		}
		parsed[i] = pm
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()

	c, reused, err := p.acquire(ctx)
	if err != nil {
		return 0, err
	}
	if deadline, ok := ctx.Deadline(); ok {
		if err = c.rawConn.SetDeadline(deadline); err != nil {
			p.discard(c)
			if !reused {
				return 0, err
			}
			c, reused, err = p.acquire(ctx)
			if err != nil {
				return 0, err
			}
			_ = c.rawConn.SetDeadline(deadline)
		}
	}
	stop := context.AfterFunc(ctx, func() { _ = c.rawConn.Close() })
	defer stop()

	for i, pm := range parsed {
		if err = sendParsedOverClient(c.client, pm); err != nil {
			p.discard(c)
			// Only reconnect once if the very first message failed on a reused idle connection
			// before MAIL/DATA could have been accepted.
			if i == 0 && reused && ctx.Err() == nil {
				stop()
				client, rawConn, dialErr := p.smtp.dial(ctx, p.host, p.mode, p.tlsCfg.Clone())
				if dialErr != nil {
					return 0, dialErr
				}
				c = &pooledSMTPConn{client: client, rawConn: rawConn, lastUsed: time.Now()}
				reused = false
				stop = context.AfterFunc(ctx, func() { _ = c.rawConn.Close() })
				if err = sendParsedOverClient(c.client, pm); err != nil {
					p.discard(c)
					if ctx.Err() != nil {
						return 0, ctx.Err()
					}
					return 0, err
				}
				sent++
				continue
			}
			if ctx.Err() != nil && sent < len(messages) {
				return sent, ctx.Err()
			}
			return sent, err
		}
		sent++
	}
	p.release(c)
	return sent, nil
}

// Close shuts down all idle connections in the pool.
func (p *SMTPPool) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	idle := p.idle
	p.idle = nil
	p.mu.Unlock()
	for _, c := range idle {
		_ = c.client.Quit()
		_ = c.client.Close()
		_ = c.rawConn.Close()
	}
	return nil
}
