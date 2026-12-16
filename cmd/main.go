package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/gotd/td/session"
	"worker-telegram-backup/internal/accounts"
	"worker-telegram-backup/internal/backup"
	"worker-telegram-backup/internal/config"
	"worker-telegram-backup/internal/dashboard"
	"worker-telegram-backup/internal/tgstore"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
}

func run(ctx context.Context) error {
	action := "serve"
	if len(os.Args) > 1 {
		action = os.Args[1]
	}
	const usage = "usage: worker-telegram-backup [serve|login|accounts|migrate|reindex|dc [file-id]|benchmark file-id]"
	switch action {
	case "benchmark":
		if len(os.Args) != 3 {
			return errors.New(usage)
		}
	case "dc":
		if len(os.Args) > 3 {
			return errors.New(usage)
		}
	case "serve", "login", "accounts", "migrate", "reindex":
		if len(os.Args) > 2 {
			return errors.New(usage)
		}
	default:
		return errors.New(usage)
	}
	cfg, err := config.Bootstrap()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(cfg.DataDir, 0700); err != nil {
		return err
	}
	// Reserve the dashboard address during maintenance to avoid running a
	// second command against the same session or index on the same port.
	ln, err := net.Listen("tcp4", cfg.Address)
	if err != nil {
		return fmt.Errorf("stop the running worker or check DASHBOARD_PORT: %w", err)
	}
	defer ln.Close()
	db, err := accounts.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	defer db.Close()
	cfg, err = db.WorkerConfig(cfg)
	if err != nil {
		return err
	}
	if action != "serve" && action != "migrate" && (!cfg.Ready() || action == "login" && cfg.APIID == 0) {
		return fmt.Errorf("configure Telegram in the dashboard first: http://%s", cfg.Address)
	}
	if cfg.Mode == "local" && action == "serve" {
		return serve(ctx, ln, cfg, db)
	}
	if cfg.Mode == "local" && action != "login" && action != "migrate" {
		if action == "accounts" {
			return errors.New("accounts requires BACKUP_MODE=telegram")
		}
		dir := filepath.Join(cfg.DataDir, "local")
		service, err := backup.Open(filepath.Join(dir, "index"), backup.Local{Root: filepath.Join(dir, "objects")}, cfg.PartSize)
		if err != nil {
			return err
		}
		return command(ctx, cfg, action, dir, service)
	}
	if done, err := db.Imported(); err != nil {
		return err
	} else if !done {
		var source, processed int64
		path := filepath.Join(cfg.DataDir, "session.json")
		if _, statErr := os.Stat(path); statErr == nil {
			source, processed, err = config.LegacyChannels()
			if err != nil {
				return err
			}
			if _, err = (&session.Loader{Storage: &session.FileStorage{Path: path}}).Load(ctx); err != nil {
				return fmt.Errorf("cannot import old session: %w", err)
			}
		}
		if err = db.Import(source, processed); err != nil {
			return err
		}
	}
	if action == "serve" {
		return serve(ctx, ln, cfg, db)
	}
	manager := tgstore.NewManager(ctx, cfg, db)
	defer manager.Close()
	if action == "login" {
		return manager.TerminalLogin(ctx)
	}
	service, err := manager.Open(action != "migrate")
	if err != nil {
		return err
	}
	if action == "migrate" {
		users, err := db.List()
		if err != nil {
			return err
		}
		for _, u := range users {
			if _, err = (&session.Loader{Storage: db.Session(u.ID)}).Load(ctx); err != nil {
				return fmt.Errorf("check imported session %d: %w", u.ID, err)
			}
		}
		s := manager.Selected()
		saved, err := db.WorkerConfig(cfg)
		if err != nil || saved != cfg {
			return errors.New("failed to verify database settings")
		}
		fmt.Printf("SQLite verified | accounts=%d storage=%d main=%d files=%d\n", len(users), s.Storage, s.Main, len(service.List()))
		fmt.Printf("Settings | version=%d app=%t phone=%t partBytes=%d threads=%d parallel=%d max=%d\n", cfg.Version, cfg.APIID > 0, cfg.Phone != "", cfg.PartSize, cfg.DownloadThreads, cfg.DownloadParallelParts, cfg.DownloadMaxThreads)
		return nil
	}
	{
		check, cancel := context.WithTimeout(ctx, 95*time.Second)
		defer cancel()
		if err = manager.WaitReady(check); err != nil {
			return err
		}
		if action == "accounts" {
			snap := manager.Snapshot()
			fmt.Printf("Storage %d | ready: upload=%d download=%d stream=%d delete=%d\n", snap.Settings.Storage, snap.Pool.Upload, snap.Pool.Download, snap.Pool.Stream, snap.Pool.Delete)
			for _, u := range snap.Users {
				fmt.Printf("#%d %q main=%t status=%s access=%t", u.ID, u.Name, u.ID == snap.Settings.Main, u.State, u.Accessible)
				for _, ch := range u.Channels {
					if ch.ID == snap.Settings.Storage {
						fmt.Printf(" channel=%q owner=%t admin=%t allowed=%+v", ch.Title, ch.Owner, ch.Admin, ch.Allowed)
					}
				}
				fmt.Println()
			}
			return nil
		}
	}
	return command(ctx, cfg, action, cfg.DataDir, service)
}

func command(ctx context.Context, cfg config.Config, action, dir string, service *backup.Service) error {
	var err error
	if action == "dc" {
		if cfg.Mode != "telegram" {
			return backup.ErrNoDC
		}
		checkCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		if len(os.Args) == 3 {
			f, err := service.CheckFileDC(checkCtx, os.Args[2])
			if err != nil {
				return err
			}
			parts := make([]int, len(f.Parts))
			for i, p := range f.Parts {
				parts[i] = p.DCID
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]any{"partDCs": parts, "checkedAt": f.DCCheckedAt})
		}
		info, err := service.InspectDC(checkCtx)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(info)
	}
	if action == "reindex" {
		before := len(service.List())
		if err = service.Reindex(ctx); err != nil {
			return err
		}
		log.Printf("Restored %d missing entries, %d total", len(service.List())-before, len(service.List()))
		return nil
	}
	tmp := filepath.Join(dir, "tmp")
	if err = os.MkdirAll(tmp, 0700); err != nil {
		return err
	}
	if action == "benchmark" {
		out := json.NewEncoder(os.Stdout)
		var last time.Time
		return service.Benchmark(ctx, os.Args[2], tmp, func(e backup.BenchmarkEvent) error {
			if e.Stage == "reading" && time.Since(last) < 10*time.Second {
				return nil
			}
			last = time.Now()
			return out.Encode(e)
		})
	}
	return errors.New("unsupported command")
}

func serve(ctx context.Context, ln net.Listener, cfg config.Config, db *accounts.DB) error {
	ui, err := dashboard.NewWorker(ctx, cfg, db)
	if err != nil {
		return err
	}
	defer ui.Close()
	server := &http.Server{
		Handler: ui, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	log.Printf("Telegram Backup | %s | http://%s", cfg.Mode, cfg.Address)
	if cfg.PublicDashboard() {
		log.Print("WARNING: Public HTTP dashboard has no authentication. Anyone able to reach it can manage accounts and delete files.")
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 50*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			return server.Close()
		}
		return nil
	}
}
