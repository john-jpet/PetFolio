package sync

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Webhook validation errors (spec §29.2).
var (
	ErrBadSignature   = errors.New("webhook signature verification failed")
	ErrMissingHeaders = errors.New("webhook is missing required headers")
	ErrDuplicate      = errors.New("webhook delivery already processed")
	ErrPayloadTooBig  = errors.New("webhook payload exceeds the size limit")
)

// MaxPayloadBytes bounds an accepted webhook body (spec §29.2 "payload size").
const MaxPayloadBytes = 5 << 20 // 5 MiB

// PushEvent is the subset of a GitHub push payload PetFolio acts on.
type PushEvent struct {
	Ref        string `json:"ref"`
	After      string `json:"after"`
	Before     string `json:"before"`
	Deleted    bool   `json:"deleted"`
	Repository struct {
		ID            int64  `json:"id"`
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
	} `json:"repository"`
}

// Branch returns the branch name from the ref, or "" for tags and other refs.
func (p *PushEvent) Branch() string {
	const prefix = "refs/heads/"
	if strings.HasPrefix(p.Ref, prefix) {
		return strings.TrimPrefix(p.Ref, prefix)
	}
	return ""
}

// WebhookReceiver validates and records incoming deliveries.
type WebhookReceiver struct {
	pool   *pgxpool.Pool
	secret string
}

// NewWebhookReceiver constructs a receiver.
func NewWebhookReceiver(pool *pgxpool.Pool, secret string) *WebhookReceiver {
	return &WebhookReceiver{pool: pool, secret: secret}
}

// VerifySignature checks the HMAC-SHA256 signature GitHub sends (spec §29.2).
//
// Uses a constant-time comparison: a naive == leaks timing information that can
// be used to forge a signature byte by byte.
func (w *WebhookReceiver) VerifySignature(payload []byte, signatureHeader string) error {
	if w.secret == "" {
		return errors.New("no webhook secret configured; refusing to accept unverified deliveries")
	}
	if signatureHeader == "" {
		return ErrMissingHeaders
	}

	const prefix = "sha256="
	if !strings.HasPrefix(signatureHeader, prefix) {
		return fmt.Errorf("%w: expected a %s prefix", ErrBadSignature, prefix)
	}
	provided, err := hex.DecodeString(strings.TrimPrefix(signatureHeader, prefix))
	if err != nil {
		return fmt.Errorf("%w: signature is not valid hex", ErrBadSignature)
	}

	mac := hmac.New(sha256.New, []byte(w.secret))
	mac.Write(payload)
	expected := mac.Sum(nil)

	if !hmac.Equal(provided, expected) {
		return ErrBadSignature
	}
	return nil
}

// RecordDelivery persists a delivery ID, returning ErrDuplicate if it has been
// seen before.
//
// This is what makes duplicate-webhook safety structural rather than
// best-effort: delivery_id is the primary key, so a replay collides on insert
// and cannot be processed twice (spec §28.1, §32.1).
func (w *WebhookReceiver) RecordDelivery(ctx context.Context, deliveryID, eventType string, payload []byte, repositoryUUID string) error {
	if deliveryID == "" {
		return ErrMissingHeaders
	}

	sum := sha256.Sum256(payload)
	var repoArg any
	if repositoryUUID != "" {
		repoArg = repositoryUUID
	}

	tag, err := w.pool.Exec(ctx, `
		INSERT INTO webhook_deliveries (delivery_id, event_type, repository_id, payload_hash)
		VALUES ($1, $2, $3::uuid, $4)
		ON CONFLICT (delivery_id) DO NOTHING`,
		deliveryID, eventType, repoArg, hex.EncodeToString(sum[:]))
	if err != nil {
		return fmt.Errorf("recording webhook delivery: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrDuplicate
	}
	return nil
}

// MarkProcessed records that a delivery finished processing.
func (w *WebhookReceiver) MarkProcessed(ctx context.Context, deliveryID string) error {
	_, err := w.pool.Exec(ctx,
		`UPDATE webhook_deliveries SET processed_at = NOW() WHERE delivery_id = $1`, deliveryID)
	if err != nil {
		return fmt.Errorf("marking delivery processed: %w", err)
	}
	return nil
}

// ParsePush decodes a push payload.
func ParsePush(payload []byte) (*PushEvent, error) {
	if len(payload) > MaxPayloadBytes {
		return nil, ErrPayloadTooBig
	}
	var ev PushEvent
	if err := json.Unmarshal(payload, &ev); err != nil {
		return nil, fmt.Errorf("decoding push payload: %w", err)
	}
	return &ev, nil
}

// ZeroSHA is the all-zero SHA GitHub sends for branch deletions.
const ZeroSHA = "0000000000000000000000000000000000000000"

// Actionable reports whether a push should trigger a sync, and why not if it
// should be ignored.
func (p *PushEvent) Actionable(indexedBranch string) (bool, string) {
	if p.Deleted || p.After == ZeroSHA {
		return false, "branch deletion"
	}
	branch := p.Branch()
	if branch == "" {
		return false, "not a branch ref (tag or other)"
	}
	if branch != indexedBranch {
		return false, fmt.Sprintf("push to %q, indexing %q", branch, indexedBranch)
	}
	if p.After == "" {
		return false, "no head commit in payload"
	}
	return true, ""
}
