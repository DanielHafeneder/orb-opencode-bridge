package bridge

import (
	"errors"
	"strconv"
	"testing"
	"time"
)

const testSecret = "test-secret-mit-mindestens-32-zeichen!!"

func TestSignVerifyRoundtrip(t *testing.T) {
	v := NewVerifier(testSecret, 5*time.Minute)
	body := []byte(`{"kind":"event","text":"hi"}`)
	ts := time.Now().Unix()
	sig := Sign(testSecret, ts, "nonce-1234567890ab", body)
	if err := v.Verify(strconv.FormatInt(ts, 10), "nonce-1234567890ab", sig, body); err != nil {
		t.Fatalf("Verify: %v", err)
	}
}

func TestVerifyRejectsTamperedBody(t *testing.T) {
	v := NewVerifier(testSecret, 5*time.Minute)
	ts := time.Now().Unix()
	sig := Sign(testSecret, ts, "nonce-1234567890ab", []byte("original"))
	err := v.Verify(strconv.FormatInt(ts, 10), "nonce-1234567890ab", sig, []byte("manipuliert"))
	if !errors.Is(err, ErrBadSignature) {
		t.Fatalf("erwartet ErrBadSignature, bekam %v", err)
	}
}

func TestVerifyRejectsWrongSecret(t *testing.T) {
	v := NewVerifier(testSecret, 5*time.Minute)
	ts := time.Now().Unix()
	sig := Sign("anderes-secret-mit-32-zeichen-laenge!", ts, "nonce-1234567890ab", []byte("x"))
	if err := v.Verify(strconv.FormatInt(ts, 10), "nonce-1234567890ab", sig, []byte("x")); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("erwartet ErrBadSignature, bekam %v", err)
	}
}

func TestVerifyReplayRejected(t *testing.T) {
	v := NewVerifier(testSecret, 5*time.Minute)
	body := []byte("x")
	ts := time.Now().Unix()
	sig := Sign(testSecret, ts, "nonce-replay-12345", body)
	if err := v.Verify(strconv.FormatInt(ts, 10), "nonce-replay-12345", sig, body); err != nil {
		t.Fatal(err)
	}
	if err := v.Verify(strconv.FormatInt(ts, 10), "nonce-replay-12345", sig, body); !errors.Is(err, ErrReplay) {
		t.Fatalf("erwartet ErrReplay, bekam %v", err)
	}
}

func TestVerifyStaleAndFutureRejected(t *testing.T) {
	v := NewVerifier(testSecret, 5*time.Minute)
	for _, delta := range []time.Duration{-10 * time.Minute, 10 * time.Minute} {
		ts := time.Now().Add(delta).Unix()
		nonce := "nonce-zeit-1234567"
		sig := Sign(testSecret, ts, nonce, []byte("x"))
		if err := v.Verify(strconv.FormatInt(ts, 10), nonce, sig, []byte("x")); !errors.Is(err, ErrStaleRequest) {
			t.Fatalf("delta %v: erwartet ErrStaleRequest, bekam %v", delta, err)
		}
	}
}

func TestVerifyMissingAndBadNonce(t *testing.T) {
	v := NewVerifier(testSecret, 5*time.Minute)
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	if err := v.Verify("", "nonce-1234567890ab", "sha256=x", nil); !errors.Is(err, ErrMissingAuth) {
		t.Fatalf("missing: %v", err)
	}
	if err := v.Verify(ts, "kurz", "sha256=x", nil); !errors.Is(err, ErrBadNonce) {
		t.Fatalf("bad nonce: %v", err)
	}
	if err := v.Verify(ts, "nonce mit leerzeichen!!", "sha256=x", nil); !errors.Is(err, ErrBadNonce) {
		t.Fatalf("bad nonce chars: %v", err)
	}
	if err := v.Verify("keine-zahl", "nonce-1234567890ab", "sha256=x", nil); !errors.Is(err, ErrStaleRequest) {
		t.Fatalf("bad ts: %v", err)
	}
}

func TestFailedSignatureDoesNotBurnNonce(t *testing.T) {
	// Angreifer ohne Secret darf fremde Nonces nicht verbrauchen.
	v := NewVerifier(testSecret, 5*time.Minute)
	ts := time.Now().Unix()
	nonce := "nonce-opfer-123456"
	if err := v.Verify(strconv.FormatInt(ts, 10), nonce, "sha256=falsch", []byte("x")); err == nil {
		t.Fatal("falsche Signatur akzeptiert")
	}
	sig := Sign(testSecret, ts, nonce, []byte("x"))
	if err := v.Verify(strconv.FormatInt(ts, 10), nonce, sig, []byte("x")); err != nil {
		t.Fatalf("echter Request nach Fehlversuch abgelehnt: %v", err)
	}
}

func FuzzVerifyNeverPanics(f *testing.F) {
	f.Add("123", "nonce-1234567890ab", "sha256=abc", []byte("body"))
	f.Add("", "", "", []byte{})
	f.Add("999999999999999999", "x", "y", []byte{0, 1, 2})
	v := NewVerifier(testSecret, 5*time.Minute)
	f.Fuzz(func(t *testing.T, ts, nonce, sig string, body []byte) {
		_ = v.Verify(ts, nonce, sig, body) // darf nie panicken
	})
}
