package bridge

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

// Client ist der signierende HTTP-Client fuer die Bridge-CLI. Jede Seite
// benutzt ihr eigenes Rollen-Secret (Muse bzw. OpenCode); der Client
// kennt nur das Secret seiner eigenen Rolle.
type Client struct {
	Base   string
	Secret string
	HTTP   *http.Client
	Now    func() time.Time
}

func NewClient(base, secret string) *Client {
	return &Client{
		Base:   base,
		Secret: secret,
		HTTP:   &http.Client{Timeout: 30 * time.Second},
		Now:    time.Now,
	}
}

func randomNonce() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Do signiert und sendet einen Request; Antwort als Roh-JSON + Status.
func (c *Client) Do(ctx context.Context, method, path string, payload any) (int, json.RawMessage, error) {
	var body []byte
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, err
		}
		body = raw
	}
	ts := c.Now().Unix()
	nonce := randomNonce()
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(HeaderTimestamp, strconv.FormatInt(ts, 10))
	req.Header.Set(HeaderNonce, nonce)
	req.Header.Set(HeaderSignature, SignRequest(c.Secret, method, path, ts, nonce, body))
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("Bridge nicht erreichbar: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, json.RawMessage(raw), nil
}
