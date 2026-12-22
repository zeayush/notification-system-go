package email

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/config"
	"github.com/zeayush/notification-system-go/internal/domain"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
	"github.com/zeayush/notification-system-go/internal/provider"
)

// fakeSMTP is a scripted SMTP server: every dial opens a fakeSession on it.
type fakeSMTP struct {
	mu        sync.Mutex
	dialErr   error
	rcpt      func(n int) error // n counts RCPTs from 1; nil accepts all
	resetErr  error
	dataDelay time.Duration

	dials, open, maxOpen, rcpts, quits int
	messages                           [][]byte
}

func (f *fakeSMTP) dial(context.Context) (*conn, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dialErr != nil {
		return nil, f.dialErr
	}
	f.dials++
	f.open++
	f.maxOpen = max(f.maxOpen, f.open)
	return &conn{s: &fakeSession{f: f}, setDeadline: func(time.Time) error { return nil }, fresh: true}, nil
}

type fakeStats struct{ dials, open, maxOpen, quits, messages int }

func (f *fakeSMTP) stats() fakeStats {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fakeStats{f.dials, f.open, f.maxOpen, f.quits, len(f.messages)}
}

func (f *fakeSMTP) set(fn func(f *fakeSMTP)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

type fakeSession struct {
	f      *fakeSMTP
	closed bool
}

func (s *fakeSession) Mail(string) error { return nil }

func (s *fakeSession) Rcpt(string) error {
	s.f.mu.Lock()
	s.f.rcpts++
	n, fn := s.f.rcpts, s.f.rcpt
	s.f.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(n)
}

func (s *fakeSession) Data() (io.WriteCloser, error) { return &fakeData{s: s}, nil }

func (s *fakeSession) Reset() error {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	return s.f.resetErr
}

func (s *fakeSession) Quit() error {
	s.f.mu.Lock()
	s.f.quits++
	s.f.mu.Unlock()
	return s.Close()
}

func (s *fakeSession) Close() error {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	if !s.closed {
		s.closed = true
		s.f.open--
	}
	return nil
}

type fakeData struct {
	s   *fakeSession
	buf bytes.Buffer
}

func (d *fakeData) Write(b []byte) (int, error) { return d.buf.Write(b) }

func (d *fakeData) Close() error {
	time.Sleep(d.s.f.dataDelay)
	d.s.f.mu.Lock()
	defer d.s.f.mu.Unlock()
	d.s.f.messages = append(d.s.f.messages, d.buf.Bytes())
	return nil
}

func testConfig() config.SMTPConfig {
	return config.SMTPConfig{
		Host:        "localhost",
		Port:        1025,
		From:        "Notify <no-reply@notify.local>",
		TLS:         config.SMTPTLSNone,
		PoolSize:    2,
		MaxPerConn:  100,
		IdleCheck:   30 * time.Second,
		MsgIDDomain: "notify.local",
	}
}

func newTestPool(t *testing.T, cfg config.SMTPConfig, f *fakeSMTP) (*Pool, *clock.Manual) {
	t.Helper()
	clk := clock.NewManual(time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC))
	p, err := newPool(cfg, clk)
	if err != nil {
		t.Fatal(err)
	}
	p.dial = f.dial
	t.Cleanup(func() { _ = p.Close() })
	return p, clk
}

func emailMsg() provider.Message {
	return provider.Message{
		DeliveryID: uuid.NewString(),
		Channel:    domain.ChannelEmail,
		Email:      &provider.EmailContent{To: "guest@example.com", Subject: "Hi", Text: "t", HTML: "<p>h</p>"},
	}
}

func send(t *testing.T, p *Pool) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, err := p.Send(ctx, emailMsg())
	return err
}

func kindOf(err error) (provider.Kind, string) {
	var pe *provider.Error
	if !errors.As(err, &pe) {
		return 255, ""
	}
	return pe.Kind, pe.Code
}

func TestPool_ReusesOneConnection(t *testing.T) {
	t.Parallel()
	f := &fakeSMTP{}
	p, _ := newTestPool(t, testConfig(), f)
	for range 5 {
		m := emailMsg()
		res, err := p.Send(t.Context(), m)
		if err != nil {
			t.Fatal(err)
		}
		if res.Provider != "smtp" || res.ProviderMsgID != "<"+m.DeliveryID+"@notify.local>" {
			t.Errorf("result %+v", res)
		}
	}
	if s := f.stats(); s.dials != 1 || s.messages != 5 {
		t.Errorf("%+v; want 1 dial and 5 messages", s)
	}
}

func TestPool_MaxPerConnReconnects(t *testing.T) {
	t.Parallel()
	f := &fakeSMTP{}
	cfg := testConfig()
	cfg.MaxPerConn = 2
	p, _ := newTestPool(t, cfg, f)
	for range 5 {
		if err := send(t, p); err != nil {
			t.Fatal(err)
		}
	}
	if s := f.stats(); s.dials != 3 || s.quits != 2 {
		t.Errorf("%+v; want 3 dials and 2 quits", s)
	}
}

func TestPool_BoundsConnections(t *testing.T) {
	t.Parallel()
	f := &fakeSMTP{dataDelay: 2 * time.Millisecond}
	cfg := testConfig()
	cfg.PoolSize = 3
	p, _ := newTestPool(t, cfg, f)
	var wg sync.WaitGroup
	errs := make(chan error, 50)
	for range 50 {
		wg.Go(func() {
			if err := send(t, p); err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if s := f.stats(); s.maxOpen > 3 || s.dials > 3 || s.messages != 50 {
		t.Errorf("%+v; want ≤3 dials, ≤3 open, 50 messages", s)
	}
}

// A 421 means the server is closing the session: retry the message, drop
// the connection, and carry on with a new one.
func TestPool_421DropsTheConnection(t *testing.T) {
	t.Parallel()
	f := &fakeSMTP{rcpt: func(n int) error {
		if n == 1 {
			return &textproto.Error{Code: 421, Msg: "4.3.2 Service shutting down"}
		}
		return nil
	}}
	p, _ := newTestPool(t, testConfig(), f)
	err := send(t, p)
	if k, code := kindOf(err); k != provider.KindRetryable || code != "smtp_4xx" {
		t.Fatalf("%v; want retryable smtp_4xx", err)
	}
	if s := f.stats(); s.open != 0 {
		t.Errorf("%d connections open after a 421", s.open)
	}
	if err := send(t, p); err != nil {
		t.Fatal(err)
	}
	if s := f.stats(); s.dials != 2 {
		t.Errorf("%d dials; want 2", s.dials)
	}
}

// A rejected recipient doesn't hurt the session: RSET, and reuse it.
func TestPool_RejectedRecipientKeepsTheSession(t *testing.T) {
	t.Parallel()
	f := &fakeSMTP{rcpt: func(n int) error {
		if n == 1 {
			return &textproto.Error{Code: 550, Msg: "5.1.1 <guest@example.com>: User unknown"}
		}
		return nil
	}}
	p, _ := newTestPool(t, testConfig(), f)
	err := send(t, p)
	if k, code := kindOf(err); k != provider.KindInvalidAddress || code != "smtp_5xx_rcpt" {
		t.Fatalf("%v; want invalid_address smtp_5xx_rcpt", err)
	}
	if strings.Contains(err.Error(), "guest@example.com") {
		t.Errorf("the address leaked into %q", err)
	}
	if err := send(t, p); err != nil {
		t.Fatal(err)
	}
	if s := f.stats(); s.dials != 1 {
		t.Errorf("%d dials; want 1 (the session survives a rejected recipient)", s.dials)
	}
}

// The regression test for the slot leak: with one slot, three broken
// sessions in a row must not leave the pool unable to dial.
func TestPool_DroppedConnectionsReleaseTheirSlots(t *testing.T) {
	t.Parallel()
	f := &fakeSMTP{rcpt: func(n int) error {
		if n <= 3 {
			return io.EOF
		}
		return nil
	}}
	cfg := testConfig()
	cfg.PoolSize = 1
	p, _ := newTestPool(t, cfg, f)
	for i := range 3 {
		err := send(t, p)
		if k, code := kindOf(err); k != provider.KindRetryable || code != "smtp_conn" {
			t.Fatalf("send %d: %v; want retryable smtp_conn", i, err)
		}
	}
	if err := send(t, p); err != nil {
		t.Fatalf("after three broken sessions: %v", err)
	}
	if s := f.stats(); s.dials != 4 {
		t.Errorf("%d dials; want 4", s.dials)
	}
}

func TestPool_DialErrorReleasesTheSlot(t *testing.T) {
	t.Parallel()
	f := &fakeSMTP{dialErr: errors.New("connection refused")}
	cfg := testConfig()
	cfg.PoolSize = 1
	p, _ := newTestPool(t, cfg, f)
	for i := range 2 {
		if k, code := kindOf(send(t, p)); k != provider.KindRetryable || code != "smtp_conn" {
			t.Fatalf("send %d: %v %s; want retryable smtp_conn", i, k, code)
		}
	}
	f.set(func(f *fakeSMTP) { f.dialErr = nil })
	if err := send(t, p); err != nil {
		t.Fatal(err)
	}
}

func TestPool_ProbesAnIdleConnection(t *testing.T) {
	t.Parallel()
	f := &fakeSMTP{}
	p, clk := newTestPool(t, testConfig(), f)
	if err := send(t, p); err != nil {
		t.Fatal(err)
	}
	// Within IdleCheck: reused as is. Past it: probed, and the probe passes.
	for _, idle := range []time.Duration{10 * time.Second, 31 * time.Second} {
		clk.Advance(idle)
		if err := send(t, p); err != nil {
			t.Fatal(err)
		}
	}
	if s := f.stats(); s.dials != 1 {
		t.Fatalf("%d dials; want 1", s.dials)
	}
	// Past it again, and the server dropped the session meanwhile.
	clk.Advance(31 * time.Second)
	f.set(func(f *fakeSMTP) { f.resetErr = io.EOF })
	if err := send(t, p); err != nil {
		t.Fatal(err)
	}
	if s := f.stats(); s.dials != 2 || s.open != 1 {
		t.Errorf("%+v; want a new connection replacing the dead one", s)
	}
}

func TestPool_WaitingForAConnectionHonoursTheContext(t *testing.T) {
	t.Parallel()
	f := &fakeSMTP{}
	cfg := testConfig()
	cfg.PoolSize = 1
	p, _ := newTestPool(t, cfg, f)
	held, err := p.acquire(t.Context()) // the only connection
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err = p.Send(ctx, emailMsg())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("%v; want a deadline error", err)
	}
	if k, _ := kindOf(err); k != provider.KindRetryable {
		t.Errorf("%v; want retryable", err)
	}
	p.release(held, true, true)
	if err := send(t, p); err != nil {
		t.Fatal(err)
	}
}

func TestPool_Close(t *testing.T) {
	t.Parallel()
	f := &fakeSMTP{}
	p, _ := newTestPool(t, testConfig(), f)
	if err := send(t, p); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if s := f.stats(); s.open != 0 || s.quits != 1 {
		t.Errorf("%+v after Close; want 0 open and 1 quit", s)
	}
	if err := send(t, p); !errors.Is(err, errClosed) {
		t.Errorf("send after Close: %v", err)
	}
	if err := p.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

func TestPool_RefusesWhatItCantSend(t *testing.T) {
	t.Parallel()
	f := &fakeSMTP{}
	p, _ := newTestPool(t, testConfig(), f)

	push := provider.Message{DeliveryID: uuid.NewString(), Channel: domain.ChannelPush}
	_, err := p.Send(t.Context(), push)
	if k, _ := kindOf(err); k != provider.KindPermanent {
		t.Errorf("no email content: %v; want permanent", err)
	}

	bad := emailMsg()
	bad.Email.To = "not an address <"
	_, err = p.Send(t.Context(), bad)
	if k, _ := kindOf(err); k != provider.KindInvalidAddress {
		t.Errorf("unparsable address: %v; want invalid_address", err)
	}
	if err != nil && strings.Contains(err.Error(), "not an address") {
		t.Errorf("the address leaked into %q", err)
	}
	if s := f.stats(); s.dials != 0 {
		t.Errorf("%d dials for messages that can't be sent", s.dials)
	}
}
