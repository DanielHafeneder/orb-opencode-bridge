package bridge

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Signaturschema (bewusst strenger als die alte Python-Version):
//
//	X-Timestamp: Unix-Sekunden
//	X-Nonce:     einmaliger Zufallswert (16-128 Zeichen)
//	X-Signature: sha256=<hex HMAC-SHA256(secret, timestamp + "." + nonce + "." + body)>
//
// Der Timestamp begrenzt die Gueltigkeit (Replay-Fenster), die Nonce wird
// serverseitig gemerkt, damit derselbe signierte Request nicht zweimal
// eingespielt werden kann.
const (
	HeaderTimestamp = "X-Timestamp"
	HeaderNonce     = "X-Nonce"
	HeaderSignature = "X-Signature"
)

var (
	ErrMissingAuth  = errors.New("fehlende Auth-Header")
	ErrBadSignature = errors.New("ungueltige Signatur")
	ErrStaleRequest = errors.New("Request zu alt oder aus der Zukunft")
	ErrReplay       = errors.New("Nonce bereits verwendet (Replay)")
	ErrBadNonce     = errors.New("Nonce ungueltig")
)

// Sign erzeugt die Signatur fuer einen Request.
func Sign(secret string, timestamp int64, nonce string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%d.%s.", timestamp, nonce)
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// Verifier prueft Signaturen und merkt sich verwendete Nonces.
type Verifier struct {
	secret string
	window time.Duration
	now    func() time.Time

	mu     sync.Mutex
	nonces map[string]time.Time // nonce -> Ablaufzeit
}

func NewVerifier(secret string, window time.Duration) *Verifier {
	if window <= 0 {
		window = 5 * time.Minute
	}
	return &Verifier{
		secret: secret,
		window: window,
		now:    time.Now,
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

// Verify prueft Timestamp, Nonce und Signatur. Bei Erfolg wird die Nonce
// verbraucht. Reihenfolge ist wichtig: erst Signatur (konstante Zeit),
// dann Replay-Check, damit ein Angreifer ohne Secret keine Nonces
// "verbrennen" kann.
func (v *Verifier) Verify(timestampHeader, nonce, signature string, body []byte) error {
	if v.secret == "" || timestampHeader == "" || nonce == "" || signature == "" {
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
	expected := Sign(v.secret, ts, nonce, body)
	if !hmac.Equal([]byte(expected), []byte(signature)) {
		return ErrBadSignature
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	// Abgelaufene Nonces aufraeumen, damit die Map nicht unbegrenzt waechst.
	for n, exp := range v.nonces {
		if now.After(exp) {
			delete(v.nonces, n)
		}
	}
	if _, seen := v.nonces[nonce]; seen {
		return ErrReplay
	}
	v.nonces[nonce] = reqTime.Add(v.window)
	return nil
}

// NonceCount ist fuer Tests/Metriken.
func (v *Verifier) NonceCount() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.nonces)
}
