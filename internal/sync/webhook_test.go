package sync

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
)

func sign(secret string, payload []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestVerifySignatureAcceptsValid(t *testing.T) {
	const secret = "local-dev-secret"
	payload := []byte(`{"ref":"refs/heads/main"}`)

	w := NewWebhookReceiver(nil, secret)
	if err := w.VerifySignature(payload, sign(secret, payload)); err != nil {
		t.Errorf("valid signature rejected: %v", err)
	}
}

func TestVerifySignatureRejectsTamperedPayload(t *testing.T) {
	const secret = "local-dev-secret"
	original := []byte(`{"ref":"refs/heads/main","after":"aaa"}`)
	signature := sign(secret, original)

	// The whole point: a modified body must not verify against the old signature.
	tampered := []byte(`{"ref":"refs/heads/main","after":"bbb"}`)

	w := NewWebhookReceiver(nil, secret)
	if err := w.VerifySignature(tampered, signature); !errors.Is(err, ErrBadSignature) {
		t.Errorf("tampered payload accepted, got err = %v", err)
	}
}

func TestVerifySignatureRejectsWrongSecret(t *testing.T) {
	payload := []byte(`{"ref":"refs/heads/main"}`)
	w := NewWebhookReceiver(nil, "correct-secret")

	if err := w.VerifySignature(payload, sign("attacker-secret", payload)); !errors.Is(err, ErrBadSignature) {
		t.Errorf("signature from the wrong secret accepted, got err = %v", err)
	}
}

func TestVerifySignatureRejectsMalformed(t *testing.T) {
	w := NewWebhookReceiver(nil, "secret")
	payload := []byte(`{}`)

	for _, header := range []string{"", "sha1=abcd", "sha256=not-hex", "abcd"} {
		if err := w.VerifySignature(payload, header); err == nil {
			t.Errorf("malformed header %q was accepted", header)
		}
	}
}

// Refusing unverified deliveries when no secret is configured is safer than
// accepting them: an unauthenticated endpoint can trigger arbitrary syncs.
func TestVerifySignatureRequiresConfiguredSecret(t *testing.T) {
	w := NewWebhookReceiver(nil, "")
	if err := w.VerifySignature([]byte(`{}`), "sha256=deadbeef"); err == nil {
		t.Error("a receiver with no secret must refuse deliveries")
	}
}

func TestParsePushAndBranch(t *testing.T) {
	ev, err := ParsePush([]byte(`{
		"ref": "refs/heads/main",
		"after": "c95daa47fa981bbc26fe411932d56cb7993d239a",
		"before": "0000000000000000000000000000000000000001",
		"repository": {"id": 1291699624, "full_name": "john-jpet/PetDB", "default_branch": "main"}
	}`))
	if err != nil {
		t.Fatalf("ParsePush: %v", err)
	}
	if ev.Branch() != "main" {
		t.Errorf("Branch() = %q, want main", ev.Branch())
	}
	if ev.Repository.ID != 1291699624 {
		t.Errorf("repository id = %d", ev.Repository.ID)
	}

	ok, reason := ev.Actionable("main")
	if !ok {
		t.Errorf("push to the indexed branch should be actionable, got %q", reason)
	}
}

// Every non-actionable case must be classified rather than silently ignored,
// so a webhook that does nothing is explainable.
func TestPushActionability(t *testing.T) {
	cases := []struct {
		name   string
		event  PushEvent
		branch string
		wantOK bool
	}{
		{
			name:   "tag push",
			event:  PushEvent{Ref: "refs/tags/v1.0.0", After: "abc"},
			branch: "main", wantOK: false,
		},
		{
			name:   "other branch",
			event:  PushEvent{Ref: "refs/heads/feature", After: "abc"},
			branch: "main", wantOK: false,
		},
		{
			name:   "branch deletion",
			event:  PushEvent{Ref: "refs/heads/main", After: ZeroSHA, Deleted: true},
			branch: "main", wantOK: false,
		},
		{
			name:   "indexed branch",
			event:  PushEvent{Ref: "refs/heads/main", After: "c95daa47"},
			branch: "main", wantOK: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, reason := tc.event.Actionable(tc.branch)
			if ok != tc.wantOK {
				t.Errorf("Actionable = %v (%q), want %v", ok, reason, tc.wantOK)
			}
			if !ok && reason == "" {
				t.Error("a non-actionable push must explain why")
			}
		})
	}
}

func TestParsePushRejectsOversizePayload(t *testing.T) {
	huge := make([]byte, MaxPayloadBytes+1)
	if _, err := ParsePush(huge); !errors.Is(err, ErrPayloadTooBig) {
		t.Errorf("oversize payload should be rejected, got %v", err)
	}
}
