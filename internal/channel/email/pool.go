package email

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"sync"
	"time"

	"github.com/zeayush/notification-system-go/internal/config"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
	"github.com/zeayush/notification-system-go/internal/provider"
)

// ProviderName is the email provider's name in metrics and on deliveries.
const ProviderName = "smtp"

// I/O bounds. A send also honours its context's deadline (the worker's
// SEND_TIMEOUT), whichever is sooner.
const (
	dialTimeout  = 10 * time.Second
	opTimeout    = 30 * time.Second
	probeTimeout = 5 * time.Second
)

var (
	errClosed     = errors.New("smtp pool is closed")
	errNoSTARTTLS = errors.New("server doesn't offer STARTTLS and SMTP_TLS is mandatory")
	errNoContent  = errors.New("message has no email content")
	errUnparsable = errors.New("recipient address doesn't parse")
)

// Socket deadlines: one in the past aborts blocked I/O; the zero time clears it.
var (
	aLongTimeAgo = time.Unix(1, 0)
	noDeadline   = time.Time{}
)

var (
	_ provider.Sender = (*Pool)(nil)
	_ session         = (*smtp.Client)(nil)
)

// session is the part of *smtp.Client the pool uses; tests fake it.
type session interface {
	Mail(from string) error
	Rcpt(to string) error
	Data() (io.WriteCloser, error)
	Reset() error
	Quit() error
	Close() error
}

// conn is one SMTP session and its bookkeeping.
type conn struct {
	s session
	// setDeadline is the TCP connection's SetDeadline: net/smtp has no
	// context support, so deadlines and cancellation go through the socket.
	setDeadline func(time.Time) error
	sent        int
	lastUsed    time.Time
	fresh       bool // just dialled: no liveness probe needed
}

// Pool sends email over a fixed-size pool of persistent SMTP sessions.
//
// slots bounds the open connections; idle holds the ones ready for reuse.
// A connection is either idle, in use by one Send, or gone, and every way of
// going (discard, MaxPerConn, Close) releases its slot in drop: a leak there
// would shrink the pool to zero after PoolSize failures.
type Pool struct {
	cfg   config.SMTPConfig
	clock clock.Clock
	from  *mail.Address
	addr  string
	slots chan struct{}
	idle  chan *conn
	dial  func(ctx context.Context) (*conn, error)

	mu     sync.Mutex // guards closed, and orders putIdle against Close
	closed bool
}

// NewPool returns a pool for cfg (validated by config.Load). It dials
// nothing until the first Send.
func NewPool(cfg config.SMTPConfig, clk clock.Clock) (*Pool, error) {
	p, err := newPool(cfg, clk)
	if err != nil {
		return nil, err
	}
	p.dial = p.dialSMTP
	return p, nil
}

func newPool(cfg config.SMTPConfig, clk clock.Clock) (*Pool, error) {
	from, err := mail.ParseAddress(cfg.From)
	if err != nil {
		return nil, fmt.Errorf("SMTP_FROM: %w", err)
	}
	if cfg.PoolSize < 1 || cfg.MaxPerConn < 1 {
		return nil, errors.New("smtp pool: PoolSize and MaxPerConn must be positive")
	}
	return &Pool{
		cfg:   cfg,
		clock: clk,
		from:  from,
		addr:  net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)),
		slots: make(chan struct{}, cfg.PoolSize),
		idle:  make(chan *conn, cfg.PoolSize),
	}, nil
}

// Name implements provider.Sender.
func (p *Pool) Name() string { return ProviderName }

// Send implements provider.Sender. The provider message ID is the
// Message-ID header, <delivery_id@SMTP_MSGID_DOMAIN>.
func (p *Pool) Send(ctx context.Context, m provider.Message) (provider.Result, error) {
	if m.Email == nil {
		return provider.Result{}, provider.Permanent("email_no_content", errNoContent)
	}
	to, err := mail.ParseAddress(m.Email.To)
	if err != nil {
		// The address isn't echoed: it would land in last_error (A12).
		return provider.Result{}, provider.InvalidAddress("email_unparsable_address", errUnparsable)
	}
	msgID := "<" + m.DeliveryID + "@" + p.cfg.MsgIDDomain + ">"
	raw, err := buildMessage(envelope{
		From:       p.from,
		To:         to,
		MessageID:  msgID,
		DeliveryID: m.DeliveryID,
		Date:       p.clock.Now(),
	}, m.Email)
	if err != nil {
		return provider.Result{}, provider.Permanent("email_build", err)
	}

	c, err := p.acquire(ctx)
	if err != nil {
		return provider.Result{}, provider.Retryable("smtp_conn", 0, err)
	}
	reusable, err := p.transact(ctx, c, to.Address, raw)
	p.release(c, err == nil, reusable)
	if err != nil {
		return provider.Result{}, err
	}
	return provider.Result{Provider: ProviderName, ProviderMsgID: msgID}, nil
}

// Close quits the idle connections and refuses further sends. Call it after
// the worker pools have stopped; a connection still in use is closed when
// its Send returns.
func (p *Pool) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	p.mu.Unlock()
	for {
		select {
		case c := <-p.idle:
			p.drop(c, true)
		default:
			return nil
		}
	}
}

// acquire returns a live connection: an idle one (probed with RSET if it sat
// longer than IdleCheck), or a new one if a slot is free, or whichever comes
// first. It waits until ctx is done.
func (p *Pool) acquire(ctx context.Context) (*conn, error) {
	for {
		c, err := p.next(ctx)
		if err != nil {
			return nil, err
		}
		if c.fresh || p.clock.Now().Sub(c.lastUsed) <= p.cfg.IdleCheck {
			return c, nil
		}
		if err := p.reset(c); err == nil {
			return c, nil
		}
		p.drop(c, false) // dead while idle: the server timed it out
	}
}

func (p *Pool) next(ctx context.Context) (*conn, error) {
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return nil, errClosed
	}
	// Prefer an idle connection to dialling a new one.
	select {
	case c := <-p.idle:
		return c, nil
	default:
	}
	select {
	case c := <-p.idle:
		return c, nil
	case p.slots <- struct{}{}:
		c, err := p.dial(ctx)
		if err != nil {
			<-p.slots
			return nil, fmt.Errorf("dial %s: %w", p.addr, err)
		}
		return c, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("waiting for an SMTP connection: %w", ctx.Err())
	}
}

// transact runs one MAIL/RCPT/DATA transaction, bounded by ctx and
// opTimeout. reusable reports whether the session can carry another message
// (after an RSET, if this one failed).
func (p *Pool) transact(ctx context.Context, c *conn, to string, raw []byte) (reusable bool, err error) {
	deadline := time.Now().Add(opTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = c.setDeadline(deadline)
	// Cancellation interrupts blocked socket I/O.
	stop := context.AfterFunc(ctx, func() { _ = c.setDeadline(aLongTimeAgo) })

	reusable, err = p.steps(c, to, raw)

	if stop() {
		_ = c.setDeadline(noDeadline)
	} else {
		reusable = false // cancelled: the socket's deadline is in the past
	}
	return reusable, err
}

func (p *Pool) steps(c *conn, to string, raw []byte) (bool, error) {
	if err := c.s.Mail(p.from.Address); err != nil {
		return reply(stageMail, err)
	}
	if err := c.s.Rcpt(to); err != nil {
		return reply(stageRcpt, err)
	}
	w, err := c.s.Data()
	if err != nil {
		return reply(stageData, err)
	}
	if _, err := w.Write(raw); err != nil {
		return reply(stageData, err) // an I/O error: the session is gone
	}
	if err := w.Close(); err != nil { // the server's verdict on the message
		return reply(stageData, err)
	}
	return true, nil
}

func reply(s stage, err error) (bool, error) { return classify(s, err) }

// release returns c after a transaction.
func (p *Pool) release(c *conn, sent, reusable bool) {
	switch {
	case !reusable:
		p.drop(c, false)
	case sent:
		c.sent++
		if c.sent >= p.cfg.MaxPerConn {
			p.drop(c, true) // relays cap messages per session
			return
		}
		p.putIdle(c)
	default:
		// A failed transaction leaves the server mid-transaction state;
		// RSET clears it.
		if err := p.reset(c); err != nil {
			p.drop(c, false)
			return
		}
		p.putIdle(c)
	}
}

func (p *Pool) putIdle(c *conn) {
	c.fresh = false
	c.lastUsed = p.clock.Now()
	p.mu.Lock()
	if !p.closed {
		p.idle <- c // never blocks: at most PoolSize connections exist
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()
	p.drop(c, true) // closed while c was in use
}

// reset sends RSET: after a failed transaction, and as the liveness probe.
func (p *Pool) reset(c *conn) error {
	_ = c.setDeadline(time.Now().Add(probeTimeout))
	defer func() { _ = c.setDeadline(noDeadline) }()
	return c.s.Reset()
}

// drop ends c and frees its slot. polite sends QUIT first; a broken session
// is just closed.
func (p *Pool) drop(c *conn, polite bool) {
	if polite {
		_ = c.setDeadline(time.Now().Add(probeTimeout))
		if err := c.s.Quit(); err != nil {
			_ = c.s.Close()
		}
	} else {
		_ = c.s.Close()
	}
	<-p.slots
}

// dialSMTP opens a session: greeting, EHLO, STARTTLS per SMTP_TLS, AUTH if a
// user is configured. net/smtp refuses PLAIN auth over an unencrypted
// connection to anything but localhost, which is the right default.
func (p *Pool) dialSMTP(ctx context.Context) (*conn, error) {
	d := net.Dialer{Timeout: dialTimeout}
	nc, err := d.DialContext(ctx, "tcp", p.addr)
	if err != nil {
		return nil, err // next wraps it with the address
	}
	deadline := time.Now().Add(dialTimeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = nc.SetDeadline(deadline)

	c, err := smtp.NewClient(nc, p.cfg.Host)
	if err != nil {
		_ = nc.Close()
		return nil, err
	}
	fail := func(err error) (*conn, error) {
		_ = c.Close()
		return nil, err
	}
	if err := c.Hello(p.cfg.MsgIDDomain); err != nil {
		return fail(err)
	}
	if p.cfg.TLS != config.SMTPTLSNone {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(&tls.Config{ServerName: p.cfg.Host, MinVersion: tls.VersionTLS12}); err != nil {
				return fail(err)
			}
		} else if p.cfg.TLS == config.SMTPTLSMandatory {
			return fail(errNoSTARTTLS)
		}
	}
	if p.cfg.User != "" {
		if err := c.Auth(smtp.PlainAuth("", p.cfg.User, p.cfg.Pass.Reveal(), p.cfg.Host)); err != nil {
			return fail(err)
		}
	}
	_ = nc.SetDeadline(noDeadline)
	return &conn{s: c, setDeadline: nc.SetDeadline, lastUsed: p.clock.Now(), fresh: true}, nil
}
