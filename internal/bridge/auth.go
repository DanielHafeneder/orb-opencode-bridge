package bridge

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Signature schema v2 (separated by role):
//
//	X-Timestamp: Unix seconds
//	X-Nonce:     one-time random value (16-128 characters)
//	X-Signature: sha256=<hex HMAC-SHA256(secret,
//	             "v2\n" + METHOD + "\n" + PATH+QUERY + "\n" +
//	             timestamp + "\n" + nonce + "\n" + body)>
//
// Method and target are signed too: a captured signature cannot be
// transferred to another endpoint. Each role (Muse or
// OpenCode) has its own secret and its own verifier; a valid
// signature from the wrong role yields 403 instead of access. The timestamp bounds
// validity, and nonces are remembered per role (replay protection).
const (
	HeaderTimestamp = "X-Timestamp"
	HeaderNonce     = "X-Nonce"
	HeaderSignature = "X-Signature"
)

// Role is the authenticated role of a request. The role follows
// solely from which secret verifies the signature; it cannot be
// asserted via header or payload.
type Role string

const (
	RoleMuse     Role = "muse"
	RoleOpenCode Role = "opencode"
)

var (
	ErrMissingAuth  = errors.New("missing auth headers")
	ErrBadSignature = errors.New("invalid signature")
	ErrStaleRequest = errors.New("request too old or from the future")
	ErrReplay       = errors.New("nonce already used (replay)")
	// ErrNonceStore: persistent consumption failed; the request
	// is rejected fail-closed instead of running without replay protection.
	ErrNonceStore = errors.New("nonce could not be consumed persistently")
	ErrBadNonce   = errors.New("invalid nonce")
)

// SignRequest creates the signature for a concrete request
// (method + target + timestamp + nonce + body).
func SignRequest(secret, method, target string, timestamp int64, nonce string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "v2\n%s\n%s\n%d\n%s\n", method, target, timestamp, nonce)
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// Verifier checks signatures and remembers used nonces.
type Verifier struct {
	role   Role
	secret string
	window time.Duration
	now    func() time.Time
	store  *NonceStore // nil = process memory only

	mu     sync.Mutex
	nonces map[string]time.Time // nonce -> expiry time
}

func NewVerifier(role Role, secret string, window time.Duration) *Verifier {
	return NewVerifierWithStore(role, secret, window, nil)
}

// NewVerifierWithStore: with a NonceStore, replay protection survives
// a bridge restart inside the replay window. Role and
// HMAC semantics stay unchanged; nonces are separated per role.
func NewVerifierWithStore(role Role, secret string, window time.Duration, store *NonceStore) *Verifier {
	if window <= 0 {
		window = 5 * time.Minute
	}
	return &Verifier{
		role:   role,
		secret: secret,
		window: window,
		now:    time.Now,
		store:  store,
		nonces: make(map[string]time.Time),
	}
}

func validNonce(n string) bool {
	if len(n) < 16 || len(n) > 128 {
		return false
	}
	for _, r := range n {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_'
		if !ok {
			return false
		}
	}
	return true
}

// Check validates timestamp, nonce format and signature, but does not
// consume the nonce. It serves to recognise a valid signature from the wrong role as 403
// without burning its nonce.
func (v *Verifier) Check(method, target, timestampHeader, nonce, signature string, body []byte) error {
	_, err := v.check(method, target, timestampHeader, nonce, signature, body)
	return err
}

func (v *Verifier) check(method, target, timestampHeader, nonce, signature string, body []byte) (time.Time, error) {
	if v.secret == "" || timestampHeader == "" || nonce == "" || signature == "" {
		return time.Time{}, ErrMissingAuth
	}
	if !validNonce(nonce) {
		return time.Time{}, ErrBadNonce
	}
	ts, err := strconv.ParseInt(strings.TrimSpace(timestampHeader), 10, 64)
	if err != nil {
		return time.Time{}, ErrStaleRequest
	}
	now := v.now()
	reqTime := time.Unix(ts, 0)
	if reqTime.Before(now.Add(-v.window)) || reqTime.After(now.Add(v.window)) {
		return time.Time{}, ErrStaleRequest
	}
	// Parse the signature strictly as sha256=<64 hex> and compare the MAC bytes in
	// constant time.
	hexPart, ok := strings.CutPrefix(signature, "sha256=")
	if !ok || len(hexPart) != 64 {
		return time.Time{}, ErrBadSignature
	}
	gotMAC, err := hex.DecodeString(hexPart)
	if err != nil {
		return time.Time{}, ErrBadSignature
	}
	expectedHex := strings.TrimPrefix(SignRequest(v.secret, method, target, ts, nonce, body), "sha256=")
	expectedMAC, _ := hex.DecodeString(expectedHex)
	if !hmac.Equal(expectedMAC, gotMAC) {
		return time.Time{}, ErrBadSignature
	}
	return reqTime, nil
}

// VerifyRequest checks like Check and consumes the nonce on success.
// Order matters: signature first (constant time), then the
// replay check, so an attacker without the secret cannot
// "burn" nonces.
func (v *Verifier) VerifyRequest(method, target, timestampHeader, nonce, signature string, body []byte) error {
	reqTime, err := v.check(method, target, timestampHeader, nonce, signature, body)
	if err != nil {
		return err
	}
	now := v.now()
	expires := reqTime.Add(v.window)
	v.mu.Lock()
	defer v.mu.Unlock()
	for n, exp := range v.nonces {
		if now.After(exp) {
			delete(v.nonces, n)
		}
	}
	if _, seen := v.nonces[nonce]; seen {
		return ErrReplay
	}
	if v.store != nil {
		seen, err := v.store.Consume(v.role, nonce, expires, now)
		if err != nil {
			return ErrNonceStore
		}
		if seen {
			return ErrReplay
		}
	}
	v.nonces[nonce] = expires
	return nil
}

// Bearer auth for Muse only: Authorization: Bearer <token> plus X-Timestamp
// and X-Nonce (replay protection like HMAC, nonce consumed persistently).
// No X-Signature allowed (no mixed auth / no downgrade).
var ErrBadBearer = errors.New("invalid bearer token")

func CheckBearerToken(configured, authorization string) error {
	if configured == "" {
		return ErrBadBearer
	}
	scheme, tok, ok := strings.Cut(authorization, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || tok == "" || strings.ContainsAny(tok, " \t") {
		return ErrBadBearer
	}
	// Compare hashes: constant time regardless of token length.
	a := sha256.Sum256([]byte(configured))
	b := sha256.Sum256([]byte(tok))
	if subtle.ConstantTimeCompare(a[:], b[:]) != 1 {
		return ErrBadBearer
	}
	return nil
}

// ConsumeNonceOnly: validate timestamp/nonce and consume persistently,
// without a signature (bearer path, token already checked in constant time).
func (v *Verifier) ConsumeNonceOnly(timestampHeader, nonce string) error {
	if timestampHeader == "" || nonce == "" {
		return ErrMissingAuth
	}
	if !validNonce(nonce) {
		return ErrBadNonce
	}
	ts, err := strconv.ParseInt(strings.TrimSpace(timestampHeader), 10, 64)
	if err != nil {
		return ErrStaleRequest
	}
	now := v.now()
	reqTime := time.Unix(ts, 0)
	if reqTime.Before(now.Add(-v.window)) || reqTime.After(now.Add(v.window)) {
		return ErrStaleRequest
	}
	expires := reqTime.Add(v.window)
	v.mu.Lock()
	defer v.mu.Unlock()
	for n, exp := range v.nonces {
		if now.After(exp) {
			delete(v.nonces, n)
		}
	}
	if _, seen := v.nonces[nonce]; seen {
		return ErrReplay
	}
	if v.store != nil {
		seen, err := v.store.Consume(v.role, nonce, expires, now)
		if err != nil {
			return ErrNonceStore
		}
		if seen {
			return ErrReplay
		}
	}
	v.nonces[nonce] = expires
	return nil
}
