package reports

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/mache-vermietung/typst-renderer/internal/typst"
)

const (
	testToken = "test-only-0123456789abcdef0123456789"
	route     = "/v1/reports/cove-restore-v1"
)

func TestCoveRender(t *testing.T) {
	if _, err := exec.LookPath("typst"); err != nil {
		t.Skip("Typst CLI is required for the rendering test")
	}

	handler, err := NewHandler(testToken, typst.CompileOptions{}, testPNG(t))
	if err != nil {
		t.Fatal(err)
	}

	payload := validRequest()
	payload.Report.Records = nil
	payload.Screenshots = []screenshot{{Caption: "Synthetic JPEG", Image: testJPEG(t)}, {Caption: "Synthetic PNG", Image: testPNG(t)}}

	for _, signer := range []string{"", "Sample reviewer"} {
		payload.Report.ReviewedBy = signer
		if signer != "" {
			payload.Report.Records = append(payload.Report.Records, row{
				Label:  "Approval override",
				Detail: strings.Repeat("Synthetic override recorded by the technician. ", 80),
			})
		}

		response := call(t, handler, route, testToken, payload)
		if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/pdf" {
			t.Fatalf("reviewer %q: status %d, body %s", signer, response.Code, response.Body)
		}

		if !bytes.HasPrefix(response.Body.Bytes(), []byte("%PDF-")) {
			t.Fatal("expected a PDF")
		}
	}
}

func TestRequestValidation(t *testing.T) {
	handler := newHandler(testToken, typst.CompileOptions{}, nil, func(context.Context, typst.CompileOptions, typst.Input) ([]byte, error) {
		return nil, typst.ErrCompileFailed
	})

	payload := validRequest()
	unknown := encode(t, payload)
	unknown = append(bytes.TrimSuffix(unknown, []byte("}")), []byte(`,"template":"arbitrary.typ"}`)...)
	invalidPNG := validRequest()
	invalidPNG.Screenshots = []screenshot{{Caption: "bad image", Image: []byte("invalid")}}
	truncatedPNG := validRequest()
	// The signature and complete IHDR pass DecodeConfig, but contain no pixel data.
	truncatedPNG.Screenshots = []screenshot{{Caption: "truncated image", Image: testPNG(t)[:33]}}
	noChecks := validRequest()
	noChecks.Report.Checks = nil

	tests := []struct {
		name, path, token, contentType string
		body                           []byte
		want                           int
	}{
		{"unauthenticated", route, "", jsonContentType, encode(t, payload), http.StatusUnauthorized},
		{"wrong token", route, "wrong", jsonContentType, encode(t, payload), http.StatusUnauthorized},
		{"unknown template", "/v1/reports/unknown", testToken, jsonContentType, nil, http.StatusNotFound},
		{"wrong media type", route, testToken, "text/plain", encode(t, payload), http.StatusUnsupportedMediaType},
		{"extra fields", route, testToken, jsonContentType, unknown, http.StatusBadRequest},
		{"extra document", route, testToken, jsonContentType, append(encode(t, payload), []byte("{}")...), http.StatusBadRequest},
		{"missing checks", route, testToken, jsonContentType, encode(t, noChecks), http.StatusBadRequest},
		{"invalid screenshot", route, testToken, jsonContentType, encode(t, invalidPNG), http.StatusBadRequest},
		{"truncated screenshot", route, testToken, jsonContentType, encode(t, truncatedPNG), http.StatusBadRequest},
		{"too large", route, testToken, jsonContentType, bytes.Repeat([]byte(" "), MaxRequestBytes+1), http.StatusRequestEntityTooLarge},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewReader(tc.body))
			r.Header.Set("Content-Type", tc.contentType)

			if tc.token != "" {
				r.Header.Set("Authorization", "Bearer "+tc.token)
			}

			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)

			if w.Code != tc.want {
				t.Fatalf("status %d, want %d", w.Code, tc.want)
			}
		})
	}
}

func TestRejectOversizedScreenshot(t *testing.T) {
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewGray(image.Rect(0, 0, 4096, 2049))); err != nil {
		t.Fatal(err)
	}

	payload := validRequest()
	payload.Screenshots = []screenshot{{Caption: "Oversized fixture", Image: data.Bytes()}}
	handler := newHandler(testToken, typst.CompileOptions{}, nil, func(context.Context, typst.CompileOptions, typst.Input) ([]byte, error) {
		return nil, typst.ErrCompileFailed
	})

	response := call(t, handler, route, testToken, payload)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", response.Code)
	}
}

func TestOversizeWithoutContentLength(t *testing.T) {
	handler := newHandler(testToken, typst.CompileOptions{}, nil, nil)
	body := ioBody{strings.NewReader(strings.Repeat(" ", MaxRequestBytes+1))}
	r := httptest.NewRequest(http.MethodPost, route, body)
	r.Header.Set("Content-Type", jsonContentType)
	r.Header.Set("Authorization", "Bearer "+testToken)

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)

	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413", w.Code)
	}
}

// ioBody hides the length from httptest.NewRequest.
type ioBody struct{ *strings.Reader }

func TestBusyCancellationAndRedaction(t *testing.T) {
	started := make(chan struct{})
	done := make(chan struct{})
	handler := newHandler(testToken, typst.CompileOptions{}, nil, func(ctx context.Context, _ typst.CompileOptions, _ typst.Input) ([]byte, error) {
		if ctx.Err() == nil {
			select {
			case <-started:
				return nil, fmt.Errorf("%w: sensitive synthetic value", typst.ErrCompileFailed)
			default:
				close(started)
				<-ctx.Done()
			}
		}

		return nil, ctx.Err()
	})

	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()

	payload := encode(t, validRequest())
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, route, bytes.NewReader(payload))
	request.Header.Set("Content-Type", jsonContentType)
	request.Header.Set("Authorization", "Bearer "+testToken)

	go func() {
		handler.ServeHTTP(httptest.NewRecorder(), request)
		close(done)
	}()

	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("first render did not start")
	}

	if got := call(t, handler, route, testToken, validRequest()); got.Code != http.StatusServiceUnavailable {
		t.Fatalf("busy renderer returned %d", got.Code)
	}

	cancel()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("render ignored cancellation")
	}

	got := call(t, handler, route, testToken, validRequest())
	if got.Code != http.StatusInternalServerError || got.Body.String() != "render failed\n" {
		t.Fatalf("unexpected error response %d %q", got.Code, got.Body.String())
	}
}

func validRequest() request {
	return request{Report: report{
		Site: "Synthetic test site", Server: "LAB-SERVER",
		RestoreAt: "Nov 28, 2026 at 00:41 UTC", CheckedAt: "Dec 2, 2026",
		Verdict: "Needs review", Summary: "The test copy started. One check needs review.",
		Checks:  []row{{Label: "Service", Result: "Fail", Detail: "The sample service was stopped."}},
		Records: []row{{Label: "Source check", Detail: "fixture-check-id"}},
	}}
}

func call(t *testing.T, handler http.Handler, path, token string, payload request) *httptest.ResponseRecorder {
	t.Helper()

	r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(encode(t, payload)))
	r.Header.Set("Content-Type", jsonContentType)
	r.Header.Set("Authorization", "Bearer "+token)

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)

	return w
}

func encode(t *testing.T, payload request) []byte {
	t.Helper()

	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}

	return encoded
}

func testPNG(t *testing.T) []byte {
	t.Helper()

	var result bytes.Buffer
	if err := png.Encode(&result, image.NewRGBA(image.Rect(0, 0, 32, 12))); err != nil {
		t.Fatal(err)
	}

	return result.Bytes()
}

func testJPEG(t *testing.T) []byte {
	t.Helper()

	var result bytes.Buffer
	if err := jpeg.Encode(&result, image.NewRGBA(image.Rect(0, 0, 48, 24)), nil); err != nil {
		t.Fatal(err)
	}

	return result.Bytes()
}
