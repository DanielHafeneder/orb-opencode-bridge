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

// Client is the signing HTTP client for the bridge CLI. Each side
// uses its own role secret (Muse or OpenCode); the client
// knows only the secret of its own role.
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

// Do signs and sends a request; the response is raw JSON + status.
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
		return 0, nil, fmt.Errorf("bridge unreachable: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, json.RawMessage(raw), nil
}
