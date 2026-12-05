// Command typst-report-renderer runs the HTTP service for built-in report templates.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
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
	errSocketDir = errors.New("renderer socket directory must be writable only by its owner")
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
	tlsFiles, err := reportTLSFiles()
	if err != nil {
		return err
	}

	if len(os.Args) == 2 && os.Args[1] == "healthcheck" {
		return healthcheck(ctx, "127.0.0.1"+listenAddr, tlsFiles)
	}

	serverTLS, err := tlsFiles.serverConfig()
	if err != nil {
		return err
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

	token, err := reportToken()
	if err != nil {
		return err
	}

	handler, err := reports.NewHandler(token, opts, logo)
	if err != nil {
		return err
	}

	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	if _, checkErr := typst.CheckBinary(probeCtx, opts.BinaryPath); checkErr != nil {
		return checkErr
	}

	return serve(ctx, reportListenAddr(), handler, serverTLS, tlsFiles.socket)
}

func reportListenAddr() string {
	if os.Getenv("REPORT_RENDERER_LOOPBACK_ONLY") == "1" {
		return "127.0.0.1" + listenAddr
	}

	return listenAddr
}

func serve(ctx context.Context, addr string, handler http.Handler, tlsConfig *tls.Config, socket string) error {
	listener, err := openReportListener(ctx, addr, socket)
	if err != nil {
		return err
	}

	defer func() { _ = listener.Close() }()

	server := &http.Server{
		Addr:              addr,
		Handler:           handler,
		TLSConfig:         tlsConfig,
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       12 * time.Second,
		WriteTimeout:      40 * time.Second,
		IdleTimeout:       20 * time.Second,
		MaxHeaderBytes:    8 << 10,
	}

	result := make(chan error, 1)

	go func() {
		if tlsConfig != nil {
			result <- server.ServeTLS(listener, "", "")

			return
		}

		result <- server.Serve(listener)
	}()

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

func openReportListener(ctx context.Context, addr, socket string) (net.Listener, error) {
	if socket == "" {
		var config net.ListenConfig

		return config.Listen(ctx, "tcp", addr)
	}

	directory, err := os.Lstat(filepath.Dir(socket))
	if err != nil || !directory.IsDir() || directory.Mode().Perm()&0o022 != 0 {
		return nil, errSocketDir
	}

	// ListenUnix fails if the path already exists and unlinks only on close.
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return nil, err
	}

	// #nosec G302 -- this is a Unix socket, and the trusted caller group needs write access to connect.
	if err := os.Chmod(socket, 0o660); err != nil {
		_ = listener.Close()

		return nil, err
	}

	return listener, nil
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

func healthcheck(ctx context.Context, addr string, tlsFiles tlsFileConfig) error {
	clientTLS, err := tlsFiles.clientConfig()
	if err != nil {
		return err
	}

	scheme := "http"
	if clientTLS != nil {
		scheme = "https"
	}

	transport := &http.Transport{TLSClientConfig: clientTLS}

	if tlsFiles.socket != "" {
		var dialer net.Dialer

		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", tlsFiles.socket)
		}
	}

	defer transport.CloseIdleConnections()

	client := http.Client{
		Timeout:   2 * time.Second,
		Transport: transport,
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+"://"+addr+"/healthz", http.NoBody)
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
