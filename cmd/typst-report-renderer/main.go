// Command typst-report-renderer runs the HTTP service for built-in report templates.
package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/mache-vermietung/typst-renderer/internal/reports"
	"github.com/mache-vermietung/typst-renderer/internal/typst"
)

const (
	listenAddr = ":8080"
	logoLimit  = 1 << 20
)

var (
	errUnhealthy = errors.New("report renderer is not ready")
	errLogoSize  = errors.New("renderer logo exceeds 1 MiB")
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx)

	stop()

	if err != nil {
		slog.Error("report renderer stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	if len(os.Args) == 2 && os.Args[1] == "healthcheck" {
		return healthcheck(ctx)
	}

	opts := typst.CompileOptions{
		BinaryPath:  os.Getenv("TYPST_BINARY_PATH"),
		PackagePath: os.Getenv("RENDERER_PACKAGE_PATH"),
		FontPath:    os.Getenv("RENDERER_FONT_PATH"),
	}

	logo, err := readLogo(os.Getenv("REPORT_RENDERER_LOGO_PATH"))
	if err != nil {
		return err
	}

	handler, err := reports.NewHandler(strings.TrimSpace(os.Getenv("REPORT_RENDERER_TOKEN")), opts, logo)
	if err != nil {
		return err
	}

	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	if _, checkErr := typst.CheckBinary(probeCtx, opts.BinaryPath); checkErr != nil {
		return checkErr
	}

	return serve(ctx, reportListenAddr(), handler)
}

func reportListenAddr() string {
	if os.Getenv("REPORT_RENDERER_LOOPBACK_ONLY") == "1" {
		return "127.0.0.1" + listenAddr
	}

	return listenAddr
}

func serve(ctx context.Context, addr string, handler http.Handler) error {
	server := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       12 * time.Second,
		WriteTimeout:      40 * time.Second,
		IdleTimeout:       20 * time.Second,
		MaxHeaderBytes:    8 << 10,
	}

	result := make(chan error, 1)
	go func() { result <- server.ListenAndServe() }()

	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()

		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()

			return err
		}

		return nil
	}
}

func readLogo(path string) ([]byte, error) {
	if path == "" {
		return nil, nil
	}

	// #nosec G304 G703 -- path is server configuration, never a render request value.
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}

	defer func() { _ = file.Close() }()

	data, err := io.ReadAll(io.LimitReader(file, logoLimit+1))
	if err == nil && len(data) > logoLimit {
		return nil, errLogoSize
	}

	return data, err
}

func healthcheck(ctx context.Context) error {
	client := http.Client{
		Timeout:   2 * time.Second,
		Transport: &http.Transport{},
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1"+listenAddr+"/healthz", http.NoBody)
	if err != nil {
		return err
	}

	response, err := client.Do(request)
	if err != nil {
		return err
	}

	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusNoContent {
		return errUnhealthy
	}

	return nil
}
