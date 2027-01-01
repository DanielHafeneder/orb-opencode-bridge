package bridge

import (
	"errors"
	"strconv"
	"testing"
	"time"
)

const testSecret = "muse-test-secret-mindestens-32-zeichen!!"
const testMuseBearerToken = "muse-bearer-test-token-0123456789abcdef-XYZ_"
const testOpenCodeSecret = "opencode-test-secret-mindestens-32-zeich!"

func TestSignVerifyRoundtrip(t *testing.T) {
	v := NewVerifier(RoleMuse, testSecret, 5*time.Minute)
	body := []byte(`{"kind":"event","text":"hi"}`)
	ts := time.Now().Unix()
	sig := SignRequest(testSecret, "POST", "/webhook/muse", ts, "nonce-1234567890ab", body)
	if err := v.VerifyRequest("POST", "/webhook/muse", strconv.FormatInt(ts, 10), "nonce-1234567890ab", sig, body); err != nil {
		t.Fatalf("Verify: %v", err)
	}
}

func TestVerifyRejectsTamperedBody(t *testing.T) {
	v := NewVerifier(RoleMuse, testSecret, 5*time.Minute)
	ts := time.Now().Unix()
	sig := SignRequest(testSecret, "POST", "/webhook/muse", ts, "nonce-1234567890ab", []byte("original"))
	err := v.VerifyRequest("POST", "/webhook/muse", strconv.FormatInt(ts, 10), "nonce-1234567890ab", sig, []byte("tampered"))
	if !errors.Is(err, ErrBadSignature) {
		t.Fatalf("expected ErrBadSignature, got %v", err)
	}
}

func TestVerifyRejectsWrongSecret(t *testing.T) {
	v := NewVerifier(RoleMuse, testSecret, 5*time.Minute)
	ts := time.Now().Unix()
	sig := SignRequest("other-secret-with-32-characters-long!", "POST", "/webhook/muse", ts, "nonce-1234567890ab", []byte("x"))
	if err := v.VerifyRequest("POST", "/webhook/muse", strconv.FormatInt(ts, 10), "nonce-1234567890ab", sig, []byte("x")); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("expected ErrBadSignature, got %v", err)
	}
}

func TestVerifyReplayRejected(t *testing.T) {
	v := NewVerifier(RoleMuse, testSecret, 5*time.Minute)
	body := []byte("x")
	ts := time.Now().Unix()
	sig := SignRequest(testSecret, "POST", "/webhook/muse", ts, "nonce-replay-12345", body)
	if err := v.VerifyRequest("POST", "/webhook/muse", strconv.FormatInt(ts, 10), "nonce-replay-12345", sig, body); err != nil {
		t.Fatal(err)
	}
	if err := v.VerifyRequest("POST", "/webhook/muse", strconv.FormatInt(ts, 10), "nonce-replay-12345", sig, body); !errors.Is(err, ErrReplay) {
		t.Fatalf("expected ErrReplay, got %v", err)
	}
}

func TestVerifyStaleAndFutureRejected(t *testing.T) {
	v := NewVerifier(RoleMuse, testSecret, 5*time.Minute)
	for _, delta := range []time.Duration{-10 * time.Minute, 10 * time.Minute} {
		ts := time.Now().Add(delta).Unix()
		nonce := "nonce-time-1234567"
		sig := SignRequest(testSecret, "POST", "/webhook/muse", ts, nonce, []byte("x"))
		if err := v.VerifyRequest("POST", "/webhook/muse", strconv.FormatInt(ts, 10), nonce, sig, []byte("x")); !errors.Is(err, ErrStaleRequest) {
			t.Fatalf("delta %v: expected ErrStaleRequest, got %v", delta, err)
		}
	}
}

func TestVerifyMissingAndBadNonce(t *testing.T) {
	v := NewVerifier(RoleMuse, testSecret, 5*time.Minute)
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	if err := v.VerifyRequest("POST", "/webhook/muse", "", "nonce-1234567890ab", "sha256=x", nil); !errors.Is(err, ErrMissingAuth) {
		t.Fatalf("missing: %v", err)
	}
	if err := v.VerifyRequest("POST", "/webhook/muse", ts, "short", "sha256=x", nil); !errors.Is(err, ErrBadNonce) {
		t.Fatalf("bad nonce: %v", err)
	}
	if err := v.VerifyRequest("POST", "/webhook/muse", ts, "nonce with spaces!!", "sha256=x", nil); !errors.Is(err, ErrBadNonce) {
		t.Fatalf("bad nonce chars: %v", err)
	}
	if err := v.VerifyRequest("POST", "/webhook/muse", "not-a-number", "nonce-1234567890ab", "sha256=x", nil); !errors.Is(err, ErrStaleRequest) {
		t.Fatalf("bad ts: %v", err)
	}
}

func TestFailedSignatureDoesNotBurnNonce(t *testing.T) {
	// An attacker without the secret must not consume foreign nonces.
	v := NewVerifier(RoleMuse, testSecret, 5*time.Minute)
	ts := time.Now().Unix()
	nonce := "nonce-victim-12345"
	if err := v.VerifyRequest("POST", "/webhook/muse", strconv.FormatInt(ts, 10), nonce, "sha256=wrong", []byte("x")); err == nil {
		t.Fatal("wrong signature accepted")
	}
	sig := SignRequest(testSecret, "POST", "/webhook/muse", ts, nonce, []byte("x"))
	if err := v.VerifyRequest("POST", "/webhook/muse", strconv.FormatInt(ts, 10), nonce, sig, []byte("x")); err != nil {
		t.Fatalf("real request after a failed attempt rejected: %v", err)
	}
}

func FuzzVerifyNeverPanics(f *testing.F) {
	f.Add("123", "nonce-1234567890ab", "sha256=abc", []byte("body"))
	f.Add("", "", "", []byte{})
	f.Add("999999999999999999", "x", "y", []byte{0, 1, 2})
	v := NewVerifier(RoleMuse, testSecret, 5*time.Minute)
	f.Fuzz(func(t *testing.T, ts, nonce, sig string, body []byte) {
		_ = v.VerifyRequest("POST", "/webhook/muse", ts, nonce, sig, body) // must never panic
	})
}
