package sync

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// SmeeClient forwards webhook deliveries from a smee.io channel to a local
// endpoint.
//
// A local development box has no public URL, so GitHub cannot reach it
// directly. smee.io accepts the delivery and re-emits it over Server-Sent
// Events; this client subscribes and replays it locally with headers intact —
// including the signature, so HMAC validation is exercised for real rather
// than bypassed in development.
type SmeeClient struct {
	sourceURL string
	targetURL string
	client    *http.Client
}

// NewSmeeClient constructs a forwarder.
func NewSmeeClient(sourceURL, targetURL string) *SmeeClient {
	return &SmeeClient{
		sourceURL: sourceURL,
		targetURL: targetURL,
		// No timeout: the SSE connection is deliberately long-lived.
		client: &http.Client{},
	}
}

// smeeEvent is the payload smee wraps each delivery in.
type smeeEvent struct {
	Body    json.RawMessage `json:"body"`
	Query   map[string]any  `json:"query"`
	Headers map[string]any  `json:"-"`
}

// Run subscribes to the channel and forwards deliveries until the context is
// cancelled, reconnecting with backoff.
func (s *SmeeClient) Run(ctx context.Context) {
	log := slog.With("smee_source", s.sourceURL, "target", s.targetURL)
	log.Info("webhook forwarder starting")

	backoff := time.Second
	for {
		if err := ctx.Err(); err != nil {
			return
		}

		if err := s.stream(ctx, log); err != nil && ctx.Err() == nil {
			log.Warn("webhook forwarder disconnected; retrying", "err", err, "in", backoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			// Exponential backoff so a persistently down channel does not spin.
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = time.Second
	}
}

func (s *SmeeClient) stream(ctx context.Context, log *slog.Logger) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.sourceURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")

	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("smee returned %s", resp.Status)
	}
	log.Info("webhook forwarder connected")

	reader := bufio.NewReader(resp.Body)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			if err == io.EOF {
				return fmt.Errorf("stream closed")
			}
			return err
		}
		line = strings.TrimSpace(line)

		// SSE data lines carry the delivery; everything else is protocol noise.
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "{}" {
			continue
		}
		if err := s.forward(ctx, []byte(payload), log); err != nil {
			log.Warn("forwarding delivery failed", "err", err)
		}
	}
}

// forward replays one delivery against the local endpoint.
func (s *SmeeClient) forward(ctx context.Context, raw []byte, log *slog.Logger) error {
	// smee nests the original body and flattens headers as siblings.
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return fmt.Errorf("decoding smee envelope: %w", err)
	}

	bodyRaw, ok := envelope["body"]
	if !ok {
		return nil // channel keep-alive or a non-delivery message
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.targetURL, bytes.NewReader(bodyRaw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	// Carry the headers HMAC validation and dedup depend on. Without these the
	// forwarded delivery would be rejected, which is correct but useless.
	for _, header := range []struct{ key, header string }{
		{"x-hub-signature-256", "X-Hub-Signature-256"},
		{"x-github-event", "X-GitHub-Event"},
		{"x-github-delivery", "X-GitHub-Delivery"},
	} {
		if v, ok := envelope[header.key]; ok {
			var s string
			if err := json.Unmarshal(v, &s); err == nil && s != "" {
				req.Header.Set(header.header, s)
			}
		}
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)

	log.Info("forwarded webhook delivery",
		"event", req.Header.Get("X-GitHub-Event"),
		"delivery", req.Header.Get("X-GitHub-Delivery"),
		"status", resp.StatusCode)
	return nil
}
