package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	tokenFileLimit = 4 << 10
	caFileLimit    = 64 << 10
)

var (
	errTokenSources = errors.New("set only one renderer token source")
	errTokenFile    = errors.New("cannot read renderer token from the configured file")
	errTLSSettings  = errors.New("renderer HTTPS requires the certificate, key, CA file, and server name")
	errTLSRoots     = errors.New("cannot load the renderer HTTPS CA")
	errTLSKeyPair   = errors.New("cannot load the renderer HTTPS certificate and key")
	errTLSIdentity  = errors.New("renderer HTTPS certificate does not match the configured CA and server name")
	errTLSSocket    = errors.New("renderer HTTPS socket requires an absolute path and no TCP loopback setting")
	errInvalidFile  = errors.New("expected a bounded regular file")
)

type tlsFileConfig struct {
	certFile   string
	keyFile    string
	caFile     string
	serverName string
	socket     string
}

func reportToken() (string, error) {
	token := os.Getenv("REPORT_RENDERER_TOKEN")

	path := os.Getenv("REPORT_RENDERER_TOKEN_FILE")
	if path == "" {
		return strings.TrimSpace(token), nil
	}

	if token != "" {
		return "", errTokenSources
	}

	raw, err := readSmallFile(path, tokenFileLimit)
	if err != nil {
		return "", errTokenFile
	}

	return strings.TrimSpace(string(raw)), nil
}

func reportTLSFiles() (tlsFileConfig, error) {
	settings := tlsFileConfig{
		certFile:   os.Getenv("REPORT_RENDERER_TLS_CERT_FILE"),
		keyFile:    os.Getenv("REPORT_RENDERER_TLS_KEY_FILE"),
		caFile:     os.Getenv("REPORT_RENDERER_TLS_CA_FILE"),
		serverName: os.Getenv("REPORT_RENDERER_TLS_SERVER_NAME"),
		socket:     os.Getenv("REPORT_RENDERER_TLS_SOCKET"),
	}

	if settings != (tlsFileConfig{}) &&
		(settings.certFile == "" || settings.keyFile == "" || settings.caFile == "" || settings.serverName == "") {
		return tlsFileConfig{}, errTLSSettings
	}

	if settings.socket != "" && (!filepath.IsAbs(settings.socket) || os.Getenv("REPORT_RENDERER_LOOPBACK_ONLY") == "1") {
		return tlsFileConfig{}, errTLSSocket
	}

	return settings, nil
}

func (settings tlsFileConfig) clientConfig() (*tls.Config, error) {
	if settings == (tlsFileConfig{}) {
		return nil, nil
	}

	data, err := readSmallFile(settings.caFile, caFileLimit)
	if err != nil {
		return nil, errTLSRoots
	}

	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(data) {
		return nil, errTLSRoots
	}

	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    roots,
		ServerName: settings.serverName,
	}, nil
}

func (settings tlsFileConfig) serverConfig() (*tls.Config, error) {
	client, err := settings.clientConfig()
	if err != nil || client == nil {
		return nil, err
	}

	certificate, err := tls.LoadX509KeyPair(settings.certFile, settings.keyFile)
	if err != nil {
		return nil, errTLSKeyPair
	}

	if err = verifyServerCertificate(certificate, client); err != nil {
		return nil, err
	}

	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{certificate},
	}, nil
}

func verifyServerCertificate(certificate tls.Certificate, client *tls.Config) error {
	leaf, err := x509.ParseCertificate(certificate.Certificate[0])
	if err != nil {
		return errTLSKeyPair
	}

	intermediates := x509.NewCertPool()

	for _, der := range certificate.Certificate[1:] {
		parsed, parseErr := x509.ParseCertificate(der)
		if parseErr != nil {
			return errTLSKeyPair
		}

		intermediates.AddCert(parsed)
	}

	_, err = leaf.Verify(x509.VerifyOptions{
		DNSName:       client.ServerName,
		Roots:         client.RootCAs,
		Intermediates: intermediates,
	})
	if err != nil {
		return errTLSIdentity
	}

	return nil
}

func readSmallFile(path string, limit int64) ([]byte, error) {
	// #nosec G703 -- path is server configuration, never a render request value.
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errInvalidFile
	}

	// #nosec G304 G703 -- path is server configuration, never a render request value.
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}

	defer func() { _ = file.Close() }()

	value, err := io.ReadAll(io.LimitReader(file, limit+1))
	if int64(len(value)) > limit {
		return nil, errInvalidFile
	}

	return value, err
}
