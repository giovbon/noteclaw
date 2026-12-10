package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"noteclaw/internal/assets"
	"noteclaw/internal/config"
	"noteclaw/internal/httpapi"
	"noteclaw/internal/share"
	"noteclaw/internal/vault"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	log.SetPrefix("noteclaw: ")

	assetsStore := assets.New()
	cfg, err := config.Load("", assetsStore.Version)
	if err != nil {
		log.Fatalf("configuration: %v", err)
	}

	v, err := vault.New(cfg.Storage.NotesDir)
	if err != nil {
		log.Fatalf("notes directory %q: %v", cfg.Storage.NotesDir, err)
	}

	shares := share.New(v.Root())
	srv := httpapi.New(cfg, v, shares, assetsStore)

	// Warm the index in the background so the first request is not a full walk.
	go func() { _ = v.Index() }()

	addr := cfg.Server.Host + ":" + itoa(cfg.Server.Port)
	httpServer := &http.Server{
		Addr:              addr,
		Handler:           srv,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	log.Printf("NoteDiscovery %s (%s) listening on http://%s", cfg.App.Name, assetsStore.Version, addr)
	log.Printf("vault: %s", v.Root())
	if cfg.Authentication.Enabled {
		log.Printf("authentication: enabled")
	}

	done := make(chan struct{})
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
		<-sig
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(ctx)
		close(done)
	}()

	if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("server: %v", err)
	}
	<-done
	log.Printf("stopped")
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits [20]byte
	i := len(digits)
	for n > 0 {
		i--
		digits[i] = byte('0' + n%10)
		n /= 10
	}
	return string(digits[i:])
}
