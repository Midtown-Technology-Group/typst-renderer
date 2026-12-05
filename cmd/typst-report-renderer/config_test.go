package main

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestReportTokenSources(t *testing.T) {
	token := strings.Repeat("a", 32)
	path := writeTestFile(t, "bearer", []byte(token+"\n"))
	t.Setenv("REPORT_RENDERER_TOKEN", "")
	t.Setenv("REPORT_RENDERER_TOKEN_FILE", path)

	if got, err := reportToken(); err != nil || got != token {
		t.Fatal("did not load the test credential from its file")
	}

	t.Setenv("REPORT_RENDERER_TOKEN", token)

	if _, err := reportToken(); !errors.Is(err, errTokenSources) {
		t.Fatalf("simultaneous token sources: %v", err)
	}

	t.Setenv("REPORT_RENDERER_TOKEN_FILE", "")

	if got, err := reportToken(); err != nil || got != token {
		t.Fatal("did not preserve the environment credential")
	}
}

func TestReportTokenFileSize(t *testing.T) {
	path := writeTestFile(t, "bearer", []byte(strings.Repeat("a", tokenFileLimit+1)))
	t.Setenv("REPORT_RENDERER_TOKEN", "")
	t.Setenv("REPORT_RENDERER_TOKEN_FILE", path)

	if _, err := reportToken(); !errors.Is(err, errTokenFile) {
		t.Fatalf("oversized credential: %v", err)
	}
}

func TestReportTLSRequiresEverySetting(t *testing.T) {
	t.Setenv("REPORT_RENDERER_TLS_CERT_FILE", "")
	t.Setenv("REPORT_RENDERER_TLS_KEY_FILE", "")
	t.Setenv("REPORT_RENDERER_TLS_CA_FILE", "")
	t.Setenv("REPORT_RENDERER_TLS_SERVER_NAME", "")
	t.Setenv("REPORT_RENDERER_TLS_SOCKET", "")

	if settings, err := reportTLSFiles(); err != nil || settings != (tlsFileConfig{}) {
		t.Fatalf("plain HTTP settings: %v", err)
	}

	t.Setenv("REPORT_RENDERER_TLS_CERT_FILE", "server.pem")

	if _, err := reportTLSFiles(); !errors.Is(err, errTLSSettings) {
		t.Fatalf("partial HTTPS settings: %v", err)
	}
}

func TestHTTPSHealthcheckOverUnixSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix socket permissions and cleanup are verified on Linux")
	}

	files := testTLSFiles(t)
	files.socket = filepath.Join(t.TempDir(), "renderer.sock")

	config, err := files.serverConfig()
	if err != nil {
		t.Fatal(err)
	}

	listener, err := openReportListener(t.Context(), "", files.socket)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = listener.Close() })

	info, err := os.Lstat(files.socket)
	if err != nil || info.Mode().Perm() != 0o660 {
		t.Fatal("renderer socket must grant owner and group read/write")
	}

	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	_ = server.Listener.Close()
	server.Listener = listener
	server.TLS = config
	server.StartTLS()

	t.Cleanup(server.Close)

	if err := healthcheck(t.Context(), "127.0.0.1"+listenAddr, files); err != nil {
		t.Fatalf("verified Unix-socket readiness probe failed: %v", err)
	}

	server.Close()

	if _, err := os.Lstat(files.socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("listener did not clean up its own socket: %v", err)
	}
}

func TestUnixSocketDoesNotOverwriteAnExistingEntry(t *testing.T) {
	path := writeTestFile(t, "existing", []byte("untouched"))

	listener, err := openReportListener(t.Context(), "", path)
	if err == nil {
		_ = listener.Close()

		t.Fatal("accepted an existing file as a socket path")
	}

	// #nosec G304 -- the file is a test fixture under t.TempDir.
	contents, err := os.ReadFile(path)
	if err != nil || string(contents) != "untouched" {
		t.Fatal("existing file was changed")
	}
}

func TestHTTPSHealthcheckVerifiesServerIdentity(t *testing.T) {
	handler := http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/healthz" || request.Method != http.MethodGet {
			http.NotFound(response, request)

			return
		}

		response.WriteHeader(http.StatusNoContent)
	})

	files := testTLSFiles(t)

	config, err := files.serverConfig()
	if err != nil {
		t.Fatal(err)
	}

	server := httptest.NewUnstartedServer(handler)
	server.TLS = config
	server.StartTLS()

	t.Cleanup(server.Close)

	if err = healthcheck(t.Context(), server.Listener.Addr().String(), files); err != nil {
		t.Fatalf("verified readiness probe failed: %v", err)
	}

	files.serverName = "wrong.internal"

	if _, err = files.serverConfig(); !errors.Is(err, errTLSIdentity) {
		t.Fatalf("start with a mismatched name: %v", err)
	}

	if err = healthcheck(t.Context(), server.Listener.Addr().String(), files); err == nil {
		t.Fatal("readiness probe trusted a mismatched name")
	}
}

func testTLSFiles(t *testing.T) tlsFileConfig {
	t.Helper()

	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(fixture.Close)

	pair := fixture.TLS.Certificates[0]

	key, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})

	return tlsFileConfig{
		certFile:   writeTestFile(t, "server.pem", certPEM),
		keyFile:    writeTestFile(t, "server.key", keyPEM),
		caFile:     writeTestFile(t, "ca.pem", certPEM),
		serverName: fixture.Certificate().DNSNames[0],
	}
}

func writeTestFile(t *testing.T, name string, contents []byte) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}
