package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/auth"
	"github.com/nextgencontributions/finn-kirjanpito/internal/config"
	"github.com/nextgencontributions/finn-kirjanpito/internal/db"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
	"github.com/nextgencontributions/finn-kirjanpito/internal/web"
)

var version = "dev"

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	args := os.Args[1:]
	if len(args) > 0 {
		switch args[0] {
		case "reset-password":
			if len(args) > 1 {
				fmt.Fprintln(os.Stderr, "error: do not pass email or password as command-line arguments; use stdin or RESET_EMAIL / RESET_PASSWORD")
				os.Exit(2)
			}
			if err := runResetPassword(); err != nil {
				fmt.Fprintf(os.Stderr, "reset-password failed: %v\n", err)
				os.Exit(1)
			}
			return
		case "healthcheck":
			if err := runHealthcheck(); err != nil {
				fmt.Fprintf(os.Stderr, "healthcheck failed: %v\n", err)
				os.Exit(1)
			}
			return
		case "version":
			fmt.Println(version)
			return
		case "archive-verify":
			os.Exit(runArchiveVerify(args[1:], os.Stdout, os.Stderr))
		default:
			fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", args[0])
			os.Exit(2)
		}
	}

	if err := runServer(); err != nil {
		slog.Error("server exited with error", "error", err)
		os.Exit(1)
	}
}

func runServer() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	sqlDB, err := db.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	defer func() { _ = sqlDB.Close() }()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	db.StartDailyBackupLoop(ctx, sqlDB, cfg.DataDir)

	srvHandler, err := web.NewServer(cfg, sqlDB, version)
	if err != nil {
		return err
	}

	httpServer := &http.Server{
		Addr:              cfg.Addr(),
		Handler:           srvHandler.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("listening", "addr", cfg.Addr(), "version", version)
		err := httpServer.ListenAndServe()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		slog.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("graceful shutdown: %w", err)
		}
		return <-errCh
	}
}

func runResetPassword() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	email := strings.TrimSpace(os.Getenv("RESET_EMAIL"))
	password := os.Getenv("RESET_PASSWORD")

	if email == "" || password == "" {
		scanner := bufio.NewScanner(os.Stdin)
		if email == "" {
			fmt.Fprint(os.Stderr, "Email: ")
			if !scanner.Scan() {
				return errors.New("expected email on stdin or RESET_EMAIL")
			}
			email = strings.TrimSpace(scanner.Text())
		}
		if password == "" {
			fmt.Fprint(os.Stderr, "New password (min 12 chars): ")
			if !scanner.Scan() {
				return errors.New("expected new password on stdin or RESET_PASSWORD")
			}
			password = scanner.Text()
		}
		if scanErr := scanner.Err(); scanErr != nil {
			return fmt.Errorf("read stdin: %w", scanErr)
		}
	}

	sqlDB, err := db.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	defer func() { _ = sqlDB.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := auth.ResetPassword(ctx, sqlDB, email, password); err != nil {
		return err
	}
	fmt.Println("Password updated and active sessions revoked.")
	return nil
}

func runHealthcheck() error {
	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		port = "8080"
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	return nil
}

// runArchiveVerify checks a year archive offline, without a database:
// finn-kirjanpito archive-verify [-checksum HEX] [-json] ARCHIVE.zip
func runArchiveVerify(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("archive-verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	expected := fs.String("checksum", "", "independently recorded archive checksum to compare with")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: finn-kirjanpito archive-verify [-checksum HEX] [-json] ARCHIVE.zip")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return 2
	}
	report, err := reports.VerifyYearArchiveFile(fs.Arg(0))
	if err != nil {
		fmt.Fprintf(stderr, "archive-verify: %v\n", err)
		return 2
	}
	if want := strings.ToLower(strings.TrimSpace(*expected)); want != "" {
		reports.CompareArchiveRecord(&report, reports.YearArchiveRecord{ArchiveChecksum: want})
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(struct {
			OK bool `json:"ok"`
			reports.ArchiveReport
		}{report.OK(), report})
	} else {
		fmt.Fprint(stdout, report.String())
	}
	if !report.OK() {
		return 1
	}
	return 0
}
