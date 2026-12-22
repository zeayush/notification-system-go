package email

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/zeayush/notification-system-go/internal/config"
	"github.com/zeayush/notification-system-go/internal/platform/clock"
)

// mailpitImage matches deploy/docker-compose.yml.
const mailpitImage = "axllent/mailpit:v1.20"

// TestPool_Mailpit sends through a real SMTP server: 200 messages over a
// pool of 4 all arrive, with the Message-ID we set.
func TestPool_Mailpit(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: skipped under -short")
	}
	ctx := t.Context()
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        mailpitImage,
			ExposedPorts: []string{"1025/tcp", "8025/tcp"},
			WaitingFor:   wait.ForAll(wait.ForListeningPort("1025/tcp"), wait.ForListeningPort("8025/tcp")),
		},
		Started: true,
	})
	testcontainers.CleanupContainer(t, c)
	if err != nil {
		t.Fatal(err)
	}
	host, err := c.Host(ctx)
	if err != nil {
		t.Fatal(err)
	}
	smtpPort, err := c.MappedPort(ctx, "1025/tcp")
	if err != nil {
		t.Fatal(err)
	}
	apiPort, err := c.MappedPort(ctx, "8025/tcp")
	if err != nil {
		t.Fatal(err)
	}

	cfg := testConfig()
	cfg.Host, cfg.Port = host, smtpPort.Int()
	cfg.TLS = config.SMTPTLSOpportunistic
	cfg.PoolSize = 4
	p, err := NewPool(cfg, clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()

	const n = 200
	first := emailMsg()
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for i := range n {
		m := emailMsg()
		if i == 0 {
			m = first
		}
		wg.Go(func() {
			sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			if _, err := p.Send(sctx, m); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	for _, err := range errs {
		t.Error(err)
	}

	api := fmt.Sprintf("http://%s:%d/api/v1", host, apiPort.Int())
	var list struct {
		Total int `json:"total"`
	}
	getJSON(t, api+"/messages?limit=1", &list)
	if list.Total != n {
		t.Errorf("Mailpit has %d messages; want %d", list.Total, n)
	}
	var found struct {
		MessagesCount int `json:"messages_count"`
	}
	getJSON(t, api+"/search?query="+url.QueryEscape("message-id:"+first.DeliveryID+"@notify.local"), &found)
	if found.MessagesCount != 1 {
		t.Errorf("found %d messages with our Message-ID; want 1", found.MessagesCount)
	}
}

func getJSON(t *testing.T, u string, v any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: %s", u, res.Status)
	}
	if err := json.NewDecoder(res.Body).Decode(v); err != nil {
		t.Fatal(err)
	}
}
