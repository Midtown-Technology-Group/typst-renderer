// Package reports serves versioned report templates over HTTP.
package reports

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"image"

	// Register the JPEG format for screenshot validation through image.DecodeConfig.
	_ "image/jpeg"
	"image/png"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/mache-vermietung/typst-renderer/internal/typst"
)

const (
	// MaxRequestBytes includes the JSON and base64-encoded images.
	MaxRequestBytes = 12 << 20
	maxPDFBytes     = 12 << 20
	maxScreens      = 10
	maxPixels       = 24_000_000
	// An interlaced 16-bit PNG can require a full decode buffer plus a pass buffer.
	maxScreenshotPixels = 8 << 20
	maxRows             = 64
	maxLabel            = 240
	maxDetail           = 2_000
	entrypoint          = "report.typ"
	badReport           = "invalid report data"
	jsonContentType     = "application/json"
)

//go:embed cove-restore-v1.typ
var coveTemplate []byte

var (
	errInvalidReport = errors.New(badReport)
	errInvalidToken  = errors.New("renderer token must contain at least 32 non-whitespace bytes")
	errInvalidLogo   = errors.New("renderer logo must be a PNG under 1 MiB and within the pixel limit")
)

type compiler func(context.Context, typst.CompileOptions, typst.Input) ([]byte, error)

type server struct {
	tokenHash [sha256.Size]byte
	compile   compiler
	opts      typst.CompileOptions
	logo      []byte
	slot      chan struct{}
}

type request struct {
	Report      report       `json:"report"`
	Screenshots []screenshot `json:"screenshots"`
}

type report struct {
	Site       string `json:"site"`
	Server     string `json:"server"`
	RestoreAt  string `json:"restore_at"`
	CheckedAt  string `json:"checked_at"`
	Verdict    string `json:"verdict"`
	Summary    string `json:"summary"`
	ReviewedBy string `json:"reviewed_by"`
	Checks     []row  `json:"checks"`
	Records    []row  `json:"records"`
}

type row struct {
	Label  string `json:"label"`
	Result string `json:"result,omitempty"`
	Detail string `json:"detail"`
}

type screenshot struct {
	Caption string `json:"caption"`
	Image   []byte `json:"image"`
}

type templateShot struct {
	Caption string `json:"caption"`
	Path    string `json:"path"`
}

type templateData struct {
	Report report         `json:"report"`
	Shots  []templateShot `json:"shots"`
	Logo   bool           `json:"logo"`
}

// NewHandler exposes a readiness endpoint and the authenticated Cove render route.
func NewHandler(token string, opts typst.CompileOptions, logo []byte) (http.Handler, error) {
	if len(strings.TrimSpace(token)) < 32 || strings.ContainsAny(token, " \t\r\n") {
		return nil, errInvalidToken
	}

	if len(logo) > 0 {
		config, err := png.DecodeConfig(bytes.NewReader(logo))
		if err != nil || len(logo) > 1<<20 || pixels(config) == 0 {
			return nil, errInvalidLogo
		}
	}

	opts.MaxOutputBytes = maxPDFBytes

	return newHandler(token, opts, logo, typst.Compile), nil
}

func newHandler(token string, opts typst.CompileOptions, logo []byte, compile compiler) http.Handler {
	srv := &server{
		tokenHash: sha256.Sum256([]byte(token)),
		opts:      opts,
		logo:      bytes.Clone(logo),
		compile:   compile,
		slot:      make(chan struct{}, 1),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /v1/reports/cove-restore-v1", srv.render)

	return mux
}

func (s *server) render(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")

	if !s.authorized(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "authentication required", http.StatusUnauthorized)

		return
	}

	if !s.admit(w, r) {
		return
	}

	defer func() { <-s.slot }()

	input, err := readInput(http.MaxBytesReader(w, r.Body, MaxRequestBytes), s.logo)
	if err != nil {
		respondError(w, err)

		return
	}

	pdf, err := s.compile(r.Context(), s.opts, input)
	if err != nil {
		respondError(w, err)

		return
	}

	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(pdf)
}

func (s *server) authorized(r *http.Request) bool {
	if len(r.Header.Values("Authorization")) != 1 {
		return false
	}

	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	hash := sha256.Sum256([]byte(token))

	return ok && strings.EqualFold(scheme, "Bearer") && subtle.ConstantTimeCompare(hash[:], s.tokenHash[:]) == 1
}

func (s *server) admit(w http.ResponseWriter, r *http.Request) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != jsonContentType {
		http.Error(w, "expected application/json", http.StatusUnsupportedMediaType)

		return false
	}

	if r.ContentLength > MaxRequestBytes {
		http.Error(w, "report payload too large", http.StatusRequestEntityTooLarge)

		return false
	}

	select {
	case s.slot <- struct{}{}:
		return true
	default:
		w.Header().Set("Retry-After", "1")
		http.Error(w, "renderer busy", http.StatusServiceUnavailable)

		return false
	}
}

func respondError(w http.ResponseWriter, err error) {
	var sizeErr *http.MaxBytesError

	switch {
	case errors.As(err, &sizeErr), errors.Is(err, typst.ErrOutputTooLarge):
		http.Error(w, "report payload too large", http.StatusRequestEntityTooLarge)
	case errors.Is(err, errInvalidReport):
		http.Error(w, badReport, http.StatusBadRequest)
	case errors.Is(err, typst.ErrCompileTimeout), errors.Is(err, context.DeadlineExceeded):
		http.Error(w, "render timed out", http.StatusGatewayTimeout)
	default:
		// Typst diagnostics can echo report values. Keep them out of responses and logs.
		http.Error(w, "render failed", http.StatusInternalServerError)
	}
}

func readInput(body io.Reader, logo []byte) (typst.Input, error) {
	var req request

	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&req); err != nil {
		return typst.Input{}, decodeError(err)
	}

	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return typst.Input{}, decodeError(err)
	}

	if !req.Report.valid() || len(req.Screenshots) > maxScreens {
		return typst.Input{}, errInvalidReport
	}

	return prepareInput(req, logo)
}

func decodeError(err error) error {
	var sizeErr *http.MaxBytesError
	if errors.As(err, &sizeErr) {
		return sizeErr
	}

	return errInvalidReport
}

func (r report) valid() bool {
	for _, value := range []string{r.Site, r.Server, r.RestoreAt, r.CheckedAt, r.Verdict} {
		if !requiredText(value, maxLabel) {
			return false
		}
	}

	return r.validContent()
}

func (r report) validContent() bool {
	if len(r.ReviewedBy) > maxLabel || !requiredText(r.Summary, maxDetail) || len(r.Checks) == 0 {
		return false
	}

	return validRows(r.Checks, true) && validRows(r.Records, false)
}

func validRows(rows []row, requireResult bool) bool {
	if len(rows) > maxRows {
		return false
	}

	detailLimit := MaxRequestBytes
	if requireResult {
		detailLimit = maxDetail
	}

	for _, item := range rows {
		if !requiredText(item.Label, maxLabel) || !requiredText(item.Detail, detailLimit) {
			return false
		}

		if len(item.Result) > maxLabel || (requireResult && strings.TrimSpace(item.Result) == "") {
			return false
		}
	}

	return true
}

func requiredText(value string, limit int) bool {
	return len(value) <= limit && strings.TrimSpace(value) != ""
}

func prepareInput(req request, logo []byte) (typst.Input, error) {
	files := map[string][]byte{entrypoint: coveTemplate}
	data := templateData{
		Report: req.Report,
		Shots:  make([]templateShot, 0, len(req.Screenshots)),
		Logo:   len(logo) != 0,
	}

	data.Report.ReviewedBy = strings.TrimSpace(data.Report.ReviewedBy)
	if data.Report.Records == nil {
		data.Report.Records = []row{}
	}

	if data.Logo {
		files["logo.png"] = logo
	}

	totalPixels := 0

	for index, shot := range req.Screenshots {
		format, count, err := validateScreenshot(shot, maxPixels-totalPixels)
		if err != nil {
			return typst.Input{}, err
		}

		totalPixels += count
		path := fmt.Sprintf("shot-%d.%s", index, format)
		files[path] = shot.Image
		data.Shots = append(data.Shots, templateShot{Caption: shot.Caption, Path: path})
	}

	encoded, err := json.Marshal(data)
	if err != nil {
		return typst.Input{}, fmt.Errorf("encode template data: %w", err)
	}

	return typst.Input{Entrypoint: entrypoint, Files: files, DataJSON: encoded}, nil
}

func validateScreenshot(shot screenshot, remainingPixels int) (string, int, error) {
	if !requiredText(shot.Caption, maxLabel) {
		return "", 0, errInvalidReport
	}

	reader := bytes.NewReader(shot.Image)

	config, format, err := image.DecodeConfig(reader)
	if err != nil || (format != "jpeg" && format != "png") {
		return "", 0, errInvalidReport
	}

	count := pixels(config)
	if count == 0 || count > maxScreenshotPixels || count > remainingPixels {
		return "", 0, errInvalidReport
	}

	reader.Reset(shot.Image)

	if _, _, decodeErr := image.Decode(reader); decodeErr != nil {
		return "", 0, errInvalidReport
	}

	return format, count, nil
}

func pixels(config image.Config) int {
	if config.Width <= 0 || config.Height <= 0 || config.Width > maxPixels/config.Height {
		return 0
	}

	return config.Width * config.Height
}
