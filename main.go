// Orb <-> OpenCode Bridge: direkter Webhook-Kanal zwischen Orb und
// OpenCode auf Bros Mini-PC, ohne Telegram. Nur localhost/Tailscale,
// jede Nachricht HMAC-signiert. Siehe README.md.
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

	"github.com/DanielHafeneder/orb-opencode-bridge/internal/bridge"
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
	case "send-orb":
		// OpenCode -> Orb: bridge send-orb "Text"
		err = cliSend(bridge.DirToOrb, strings.Join(os.Args[2:], " "))
	case "send-opencode":
		// Orb -> OpenCode: bridge send-opencode "Prompt"
		err = cliSend(bridge.DirToOpenCode, strings.Join(os.Args[2:], " "))
	case "poll":
		// bridge poll [to_orb] -- Muse darf nur to_orb abholen.
		dir := bridge.DirToOrb
		if len(os.Args) > 2 {
			dir = os.Args[2]
		}
		if dir != bridge.DirToOrb {
			err = errors.New("poll ist nur fuer to_orb erlaubt")
		} else {
			err = cliPoll(dir)
		}
	case "ack":
		if len(os.Args) < 3 {
			err = errors.New("Verwendung: bridge ack <id>")
		} else {
			err = cliAck(os.Args[2])
		}
	case "compact":
		err = cliCompact()
	default:
		err = fmt.Errorf("unbekannter Befehl %q (serve|healthcheck|send-orb|send-opencode|poll|ack|compact)", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Fehler:", err)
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
	// Persistenter Replay-Schutz im selben Volume wie die Queue.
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
		WriteTimeout:      150 * time.Second, // synchrones Warten auf OpenCode
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go srv.RunWorker(ctx)
	// Taegliche Kompaktierung des Queue-Logs.
	go func() {
		t := time.NewTicker(24 * time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := q.Compact(); err != nil {
					log.Warn("Kompaktierung fehlgeschlagen", "err", err.Error())
				}
			}
		}
	}()

	errCh := make(chan error, 1)
	go func() {
		log.Info("Bridge laeuft", "addr", cfg.Addr(), "opencode", cfg.OpenCodeURL != "", "db", cfg.DBPath)
		errCh <- httpSrv.ListenAndServe()
	}()
	select {
	case <-ctx.Done():
		log.Info("Fahre herunter ...")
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

// bridgeClientFromEnv liest das Secret der jeweiligen Rolle. Muse-CLI
// (send-opencode/poll/ack) nutzt BRIDGE_MUSE_HMAC_SECRET, die
// OpenCode-Seite (send-orb) BRIDGE_OPENCODE_HMAC_SECRET. Kein gemeinsames
// Secret mehr.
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
		return nil, errors.New(varName + " fehlt/zu kurz")
	}
	return bridge.NewClient(base, secret), nil
}

func printResult(code int, raw json.RawMessage) error {
	fmt.Printf("HTTP %d\n%s\n", code, string(raw))
	if code < 200 || code >= 300 {
		return fmt.Errorf("Bridge antwortete mit %d", code)
	}
	return nil
}

func cliSend(direction, text string) error {
	if strings.TrimSpace(text) == "" {
		return errors.New("Text/Prompt fehlt")
	}
	role := bridge.RoleOpenCode
	if direction == bridge.DirToOpenCode {
		role = bridge.RoleClaude
	}
	c, err := bridgeClientFromEnv(role)
	if err != nil {
		return err
	}
	ctx := context.Background()
	if direction == bridge.DirToOpenCode {
		code, raw, err := c.Do(ctx, http.MethodPost, "/webhook/orb", map[string]any{"kind": "prompt", "prompt": text})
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
	c, err := bridgeClientFromEnv(bridge.RoleClaude)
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
	c, err := bridgeClientFromEnv(bridge.RoleClaude)
	if err != nil {
		return err
	}
	code, raw, err := c.Do(context.Background(), http.MethodPost, "/queue/ack", map[string]any{"id": id})
	if err != nil {
		return err
	}
	return printResult(code, raw)
}

// cliCompact ist eine rein lokale Host-Verwaltung (direkter DB-Zugriff),
// keine HTTP-Route und fuer Muse ueber das Netz nicht erreichbar.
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
	fmt.Println("Queue-Log kompaktiert:", cfg.DBPath)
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
