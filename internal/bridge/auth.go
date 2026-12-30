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

// Signaturschema v2 (rollengetrennt):
//
//	X-Timestamp: Unix-Sekunden
//	X-Nonce:     einmaliger Zufallswert (16-128 Zeichen)
//	X-Signature: sha256=<hex HMAC-SHA256(secret,
//	             "v2\n" + METHODE + "\n" + PFAD+QUERY + "\n" +
//	             timestamp + "\n" + nonce + "\n" + body)>
//
// Methode und Ziel sind mit-signiert: Eine abgefangene Signatur laesst sich
// nicht auf einen anderen Endpunkt uebertragen. Jede Rolle (Muse bzw.
// OpenCode) hat ein eigenes Secret und einen eigenen Verifier; eine gueltige
// Signatur der falschen Rolle ergibt 403 statt Zugriff. Timestamp begrenzt
// die Gueltigkeit, Nonces werden pro Rolle gemerkt (Replay-Schutz).
const (
	HeaderTimestamp = "X-Timestamp"
	HeaderNonce     = "X-Nonce"
	HeaderSignature = "X-Signature"
)

// Role ist die authentifizierte Rolle eines Requests. Die Rolle ergibt sich
// ausschliesslich daraus, welches Secret die Signatur verifiziert; sie kann
// nicht per Header oder Payload behauptet werden.
type Role string

const (
	RoleClaude   Role = "claude"
	RoleOpenCode Role = "opencode"
)

var (
	ErrMissingAuth  = errors.New("fehlende Auth-Header")
	ErrBadSignature = errors.New("ungueltige Signatur")
	ErrStaleRequest = errors.New("Request zu alt oder aus der Zukunft")
	ErrReplay       = errors.New("Nonce bereits verwendet (Replay)")
	// ErrNonceStore: persistentes Verbrauchen fehlgeschlagen; Request
	// wird fail-closed abgelehnt statt ohne Replay-Schutz zu laufen.
	ErrNonceStore = errors.New("Nonce konnte nicht persistent verbraucht werden")
	ErrBadNonce   = errors.New("Nonce ungueltig")
)

// SignRequest erzeugt die Signatur fuer einen konkreten Request
// (Methode + Ziel + Timestamp + Nonce + Body).
func SignRequest(secret, method, target string, timestamp int64, nonce string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "v2\n%s\n%s\n%d\n%s\n", method, target, timestamp, nonce)
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// Sign ist das alte Schema ohne Methode/Ziel. Nur noch fuer Tests der
// Ablehnung alter Signaturen; Server und Client nutzen SignRequest.
func Sign(secret string, timestamp int64, nonce string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%d.%s.", timestamp, nonce)
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// Verifier prueft Signaturen und merkt sich verwendete Nonces.
type Verifier struct {
	role   Role
	secret string
	window time.Duration
	now    func() time.Time
	store  *NonceStore // nil = nur Prozessspeicher

	mu     sync.Mutex
	nonces map[string]time.Time // nonce -> Ablaufzeit
}

func NewVerifier(role Role, secret string, window time.Duration) *Verifier {
	return NewVerifierWithStore(role, secret, window, nil)
}

// NewVerifierWithStore: mit NonceStore ueberlebt der Replay-Schutz
// einen Bridge-Neustart innerhalb des Replay-Fensters. Rollen- und
// HMAC-Semantik bleiben unveraendert; Nonces sind pro Rolle getrennt.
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

// Check prueft Timestamp, Nonce-Format und Signatur, verbraucht die Nonce
// aber nicht. Dient dazu, eine gueltige Signatur der falschen Rolle als 403
// zu erkennen, ohne deren Nonce zu verbrennen.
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
	// Signatur strikt als sha256=<64 hex> parsen und die MAC-Bytes in
	// konstanter Zeit vergleichen.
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

// VerifyRequest prueft wie Check und verbraucht bei Erfolg die Nonce.
// Reihenfolge ist wichtig: erst Signatur (konstante Zeit), dann
// Replay-Check, damit ein Angreifer ohne Secret keine Nonces
// "verbrennen" kann.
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

// NonceCount ist fuer Tests/Metriken.
func (v *Verifier) NonceCount() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.nonces)
}

// Bearer-Auth nur Muse: Authorization: Bearer <token> plus X-Timestamp
// und X-Nonce (Replay-Schutz wie HMAC, Nonce persistent verbraucht).
// Keine X-Signature erlaubt (keine gemischte Auth / kein Downgrade).
var ErrBadBearer = errors.New("ungueltiges Bearer-Token")

func CheckBearerToken(configured, authorization string) error {
	if configured == "" {
		return ErrBadBearer
	}
	scheme, tok, ok := strings.Cut(authorization, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || tok == "" || strings.ContainsAny(tok, " \t") {
		return ErrBadBearer
	}
	// Hashes vergleichen: konstante Zeit unabhaengig von Tokenlaenge.
	a := sha256.Sum256([]byte(configured))
	b := sha256.Sum256([]byte(tok))
	if subtle.ConstantTimeCompare(a[:], b[:]) != 1 {
		return ErrBadBearer
	}
	return nil
}

// ConsumeNonceOnly: Timestamp/Nonce pruefen und persistent verbrauchen,
// ohne Signatur (Bearer-Pfad, Token bereits konstant-zeitig geprueft).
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
