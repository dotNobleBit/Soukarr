package providers

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type testRoundTripper func(*http.Request) (*http.Response, error)

func (f testRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestAPIResponseLimit(t *testing.T) {
	for _, tt := range []struct {
		name, accept string
		status, size int
		wantLimit    bool
	}{
		{"metadata", "application/json", 200, apiResponseLimit, false},
		{"oversized metadata", "application/json", 200, apiResponseLimit + 1, true},
		{"binary success", "application/octet-stream", 200, apiResponseLimit + 1, false},
		{"binary error", "application/octet-stream", 400, apiResponseLimit + 1, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			transport := apiOriginTransport{origin: "example.invalid", base: testRoundTripper(func(req *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tt.status, Body: io.NopCloser(strings.NewReader(strings.Repeat("x", tt.size)))}, nil
			})}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.invalid", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Accept", tt.accept)
			resp, err := transport.RoundTrip(req)
			if tt.wantLimit {
				if !errors.Is(err, errResponseTooLarge) {
					t.Fatalf("expected metadata size error, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			n, err := io.Copy(io.Discard, resp.Body)
			if err != nil || n != int64(tt.size) {
				t.Fatalf("received %d bytes, error %v", n, err)
			}
		})
	}
}
