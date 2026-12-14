package providers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
)

const (
	apiTimeout        = 2 * time.Minute
	storageTimeout    = 5 * time.Minute
	redirectLimit     = 5
	artifactSizeLimit = 1 << 30 // 1 GiB of downloaded artifact data.
	apiResponseLimit  = 8 << 20 // 8 MiB of decoded metadata or error body.
)

var (
	errUnsafeRedirect   = errors.New("unsafe redirect or redirect limit exceeded")
	errArtifactTooLarge = errors.New("download exceeds the artifact size limit")
	errResponseTooLarge = errors.New("upstream API response exceeds the metadata size limit")
)

func validHTTPSURL(u *url.URL) bool {
	return u.Scheme == "https" && u.User == nil && config.ValidURLHost(u)
}

// apiOriginTransport checks every destination before any bytes or headers go
// over the network, including requests redirected inside an API client.
type apiOriginTransport struct {
	origin string
	base   http.RoundTripper
}

func (t apiOriginTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !validHTTPSURL(req.URL) || !strings.EqualFold(req.URL.Host, t.origin) {
		return nil, errUnsafeRedirect
	}
	response, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	// Successful binary responses are streamed and limited by artifactDownload.
	// API SDKs can buffer JSON and error bodies, including decompressed data.
	if response.StatusCode == http.StatusOK && req.Header.Get("Accept") == "application/octet-stream" {
		return response, nil
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, apiResponseLimit+1))
	response.Body.Close()
	if err != nil {
		return nil, err
	}
	if len(body) > apiResponseLimit {
		return nil, errResponseTooLarge
	}
	response.Body = io.NopCloser(bytes.NewReader(body))
	return response, nil
}

// storageClient uses the underlying transport without API authentication or a
// cookie jar. Its requests are built from scratch at the storage handoff.
func storageClient(transport http.RoundTripper) *http.Client {
	return &http.Client{
		Transport: transport,
		Timeout:   storageTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > redirectLimit || !validHTTPSURL(req.URL) {
				return errUnsafeRedirect
			}
			req.Header.Del("Referer")
			return nil
		},
	}
}

// artifactDownload enforces the cap even without upstream size metadata and
// keeps transport error details out of callers' logs.
type artifactDownload struct {
	body      io.ReadCloser
	ctx       context.Context
	remaining int64
	service   string
}

func (d *artifactDownload) Read(buffer []byte) (int, error) {
	if len(buffer) == 0 {
		return 0, nil
	}
	checkLimit := d.remaining == 0
	if checkLimit {
		var extra [1]byte
		buffer = extra[:]
	} else {
		buffer = buffer[:min(int64(len(buffer)), d.remaining)]
	}
	n, err := d.body.Read(buffer)
	if checkLimit && n > 0 {
		return 0, errArtifactTooLarge
	}
	d.remaining -= int64(n)
	if err == nil || err == io.EOF {
		return n, err
	}
	return n, safeRequestError(d.ctx, d.service, "read download", err)
}

func (d *artifactDownload) Close() error {
	if err := d.body.Close(); err != nil {
		return safeRequestError(d.ctx, d.service, "close download", err)
	}
	return nil
}

func safeRequestError(ctx context.Context, service, operation string, err error) error {
	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("%s %s: %w", service, operation, ctx.Err())
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("%s %s: %w", service, operation, context.Canceled)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%s %s: %w", service, operation, context.DeadlineExceeded)
	case errors.Is(err, errUnsafeRedirect):
		return fmt.Errorf("%s %s: %w", service, operation, errUnsafeRedirect)
	case errors.Is(err, errResponseTooLarge):
		return fmt.Errorf("%s %s: %w", service, operation, errResponseTooLarge)
	}
	if _, ok := errors.AsType[net.Error](err); ok {
		return fmt.Errorf("%s %s: %w", service, operation, ErrNetwork)
	}
	return fmt.Errorf("%s %s: invalid upstream response", service, operation)
}
