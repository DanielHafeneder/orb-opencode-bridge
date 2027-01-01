// Muse <-> OpenCode Bridge: direct webhook channel between Muse and
// OpenCode on the mini PC, no Telegram. Loopback/Tailscale only,
// every message HMAC-signed. See README.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/DanielHafeneder/muse-opencode-bridge/internal/bridge"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve(log)
	case "healthcheck":
		err = healthcheck()
	case "send-muse":
		// OpenCode -> Muse: bridge send-muse "text"
		err = cliSend(bridge.DirToMuse, strings.Join(os.Args[2:], " "))
	case "send-opencode":
		// Muse -> OpenCode: bridge send-opencode "prompt"
		err = cliSend(bridge.DirToOpenCode, strings.Join(os.Args[2:], " "))
	case "poll":
		// bridge poll [to_muse] -- Muse may only poll to_muse.
		dir := bridge.DirToMuse
		if len(os.Args) > 2 {
			dir = os.Args[2]
		}
		if dir != bridge.DirToMuse {
			err = errors.New("poll is only allowed for to_muse")
		} else {
			err = cliPoll(dir)
		}
	case "ack":
		if len(os.Args) < 3 {
			err = errors.New("usage: bridge ack <id>")
		} else {
			err = cliAck(os.Args[2])
		}
	case "compact":
		err = cliCompact()
	default:
		err = fmt.Errorf("unknown command %q (serve|healthcheck|send-muse|send-opencode|poll|ack|compact)", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

func serve(log *slog.Logger) error {
	cfg, err := bridge.LoadConfig()
	if err != nil {
		return err
	}
	q, err := bridge.NewQueueWithOptions(cfg.DBPath, cfg.QueueOptions())
	if err != nil {
		return err
	}
	defer q.Close()
	// Persistent replay protection in the same volume as the queue.
	nonces, err := bridge.NewNonceStore(cfg.NoncePath())
	if err != nil {
		return err
	}
	defer nonces.Close()

	var client *bridge.OpenCodeClient
	if cfg.OpenCodeURL != "" {
		client = bridge.NewOpenCodeClient(cfg.OpenCodeURL, cfg.OpenCodeUser, cfg.OpenCodePass)
		if cfg.OpenCodeDefaultAgent != "" {
			client.Agent = cfg.OpenCodeDefaultAgent
		}
		if cfg.OpenCodeDefaultProviderID != "" {
			client.ProviderID = cfg.OpenCodeDefaultProviderID
		}
		if cfg.OpenCodeDefaultModelID != "" {
			client.ModelID = cfg.OpenCodeDefaultModelID
		}
	}
	srv := bridge.NewServerWithNonceStore(cfg, q, client, log, nonces)
	httpSrv := &http.Server{
		Addr:              cfg.Addr(),
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      150 * time.Second, // synchronous wait for OpenCode
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go srv.RunWorker(ctx)
	// Daily compaction of the queue log.
	go func() {
		t := time.NewTicker(24 * time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := q.Compact(); err != nil {
					log.Warn("compaction failed", "err", err.Error())
				}
			}
		}
	}()

	errCh := make(chan error, 1)
	go func() {
		log.Info("bridge running", "addr", cfg.Addr(), "opencode", cfg.OpenCodeURL != "", "db", cfg.DBPath)
		errCh <- httpSrv.ListenAndServe()
	}()
	select {
	case <-ctx.Done():
		log.Info("shutting down ...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return httpSrv.Shutdown(shutdownCtx)
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

// bridgeClientFromEnv reads the secret for the given role. The Muse CLI
// (send-opencode/poll/ack) uses BRIDGE_MUSE_HMAC_SECRET, the
// OpenCode side (send-muse) uses BRIDGE_OPENCODE_HMAC_SECRET. No shared
// secret anymore.
func bridgeClientFromEnv(role bridge.Role) (*bridge.Client, error) {
	base := strings.TrimRight(os.Getenv("BRIDGE_URL"), "/")
	if base == "" {
		base = "http://127.0.0.1:8787"
	}
	varName := "BRIDGE_MUSE_HMAC_SECRET"
	if role == bridge.RoleOpenCode {
		varName = "BRIDGE_OPENCODE_HMAC_SECRET"
	}
	secret := os.Getenv(varName)
	if len(secret) < 32 {
		return nil, errors.New(varName + " is missing or too short")
	}
	return bridge.NewClient(base, secret), nil
}

func printResult(code int, raw json.RawMessage) error {
	fmt.Printf("HTTP %d\n%s\n", code, string(raw))
	if code < 200 || code >= 300 {
		return fmt.Errorf("bridge answered with %d", code)
	}
	return nil
}

func cliSend(direction, text string) error {
	if strings.TrimSpace(text) == "" {
		return errors.New("text/prompt is missing")
	}
	role := bridge.RoleOpenCode
	if direction == bridge.DirToOpenCode {
		role = bridge.RoleMuse
	}
	c, err := bridgeClientFromEnv(role)
	if err != nil {
		return err
	}
	ctx := context.Background()
	if direction == bridge.DirToOpenCode {
		code, raw, err := c.Do(ctx, http.MethodPost, "/webhook/muse", map[string]any{"kind": "prompt", "prompt": text})
		if err != nil {
			return err
		}
		return printResult(code, raw)
	}
	code, raw, err := c.Do(ctx, http.MethodPost, "/webhook/opencode", map[string]any{"kind": "event", "text": text})
	if err != nil {
		return err
	}
	return printResult(code, raw)
}

func cliPoll(direction string) error {
	c, err := bridgeClientFromEnv(bridge.RoleMuse)
	if err != nil {
		return err
	}
	code, raw, err := c.Do(context.Background(), http.MethodPost, "/queue/claim", map[string]any{"direction": direction, "lease_seconds": 300})
	if err != nil {
		return err
	}
	return printResult(code, raw)
}

func cliAck(id string) error {
	c, err := bridgeClientFromEnv(bridge.RoleMuse)
	if err != nil {
		return err
	}
	code, raw, err := c.Do(context.Background(), http.MethodPost, "/queue/ack", map[string]any{"id": id})
	if err != nil {
		return err
	}
	return printResult(code, raw)
}

// cliCompact is purely local host administration (direct DB access),
// not an HTTP route and not reachable by Muse over the network.
func cliCompact() error {
	cfg, err := bridge.LoadConfig()
	if err != nil {
		return err
	}
	q, err := bridge.NewQueueWithOptions(cfg.DBPath, cfg.QueueOptions())
	if err != nil {
		return err
	}
	defer q.Close()
	if err := q.Compact(); err != nil {
		return err
	}
	fmt.Println("queue log compacted:", cfg.DBPath)
	return nil
}

func healthcheck() error {
	port := os.Getenv("BRIDGE_PORT")
	if port == "" {
		port = "8787"
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get("http://127.0.0.1:" + port + "/health")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health HTTP %d", resp.StatusCode)
	}
	return nil
}
