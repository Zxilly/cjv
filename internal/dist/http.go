package dist

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/config"
)

// MaxResponseSize limits HTTP metadata reads.
const MaxResponseSize = 10 << 20 // 10 MB

// AppVersion is the running cjv's version as reported in the User-Agent of
// every request the shared client makes.
var AppVersion = "dev"

var (
	httpClient     *http.Client
	httpClientOnce sync.Once
)

type offlineKey struct{}

// WithOffline forbids network access for this operation. Cached artifacts may
// still be used. CJV_OFFLINE=1 applies the same policy to proxy invocations.
func WithOffline(ctx context.Context, enabled bool) context.Context {
	return context.WithValue(ctx, offlineKey{}, enabled)
}

func Offline(ctx context.Context) bool {
	enabled, _ := ctx.Value(offlineKey{}).(bool)
	return enabled || os.Getenv("CJV_OFFLINE") == "1"
}

// ManifestFetchError reports an HTTP response from a manifest endpoint.
type ManifestFetchError struct {
	URL        string
	StatusCode int
}

func (e *ManifestFetchError) Error() string {
	return fmt.Sprintf("failed to fetch manifest: HTTP %d", e.StatusCode)
}

func (e *ManifestFetchError) Code() cjverr.ErrorCode { return cjverr.ErrorCodeHTTP }
func (e *ManifestFetchError) Details() map[string]any {
	return map[string]any{"status_code": e.StatusCode, "url": redactURL(e.URL)}
}

// HTTPClient returns the shared HTTP client with timeout and User-Agent.
func HTTPClient() *http.Client {
	httpClientOnce.Do(func() {
		httpClient = newHTTPClient()
	})
	return httpClient
}

func newHTTPClient() *http.Client {
	timeout := 180 * time.Second
	if s := os.Getenv(config.EnvDownloadTimeout); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n > 0 {
			timeout = time.Duration(n) * time.Second
		}
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &uaTransport{
			base: http.DefaultTransport,
			ua:   "cjv/" + AppVersion,
		},
	}
}

type uaTransport struct {
	base http.RoundTripper
	ua   string
}

func (t *uaTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if Offline(req.Context()) {
		return nil, &nonRetriableError{err: &cjverr.NetworkDisabledError{URL: req.URL.Redacted()}}
	}
	if req.Header.Get("User-Agent") == "" {
		r2 := new(http.Request)
		*r2 = *req
		r2.Header = r2.Header.Clone()
		r2.Header.Set("User-Agent", t.ua)
		req = r2
	}
	return t.base.RoundTrip(req)
}

func redactURL(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "<invalid URL>"
	}
	return parsed.Redacted()
}

func validateHTTPURL(u *url.URL, label string) error {
	if u == nil || u.Host == "" {
		return fmt.Errorf("invalid %s URL", label)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if isLoopbackHost(u.Hostname()) || os.Getenv(config.EnvAllowInsecureManifest) == "1" {
			return nil
		}
		return fmt.Errorf("refusing to use insecure HTTP %s %q: use HTTPS, or set %s=1 to trust an internal mirror", label, u.Host, config.EnvAllowInsecureManifest)
	default:
		return fmt.Errorf("invalid %s URL scheme %q: only https and http are supported", label, u.Scheme)
	}
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// FetchMetadata applies the transfer retry policy to bounded metadata reads.
func FetchMetadata(ctx context.Context, rawURL string) ([]byte, error) {
	return fetchValidatedMetadata(ctx, rawURL, nil)
}

func fetchValidatedMetadata(ctx context.Context, rawURL string, validate func([]byte) error) ([]byte, error) {
	fetch := func() ([]byte, error) {
		data, err := fetchMetadata(ctx, rawURL)
		if err == nil && validate != nil {
			err = validate(data)
		}
		return data, err
	}
	if enabled, _ := ctx.Value(metadataCacheKey{}).(bool); enabled {
		return cachedMetadata(ctx, rawURL, fetch)
	}
	return fetch()
}

func fetchMetadata(ctx context.Context, rawURL string) ([]byte, error) {
	var data []byte
	err := retryTransfer(ctx, func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return &nonRetriableError{err: err}
		}
		resp, err := HTTPClient().Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close() //nolint:errcheck
		if resp.StatusCode != http.StatusOK {
			fetchErr := &ManifestFetchError{URL: rawURL, StatusCode: resp.StatusCode}
			if isNonRetriableHTTPStatus(resp.StatusCode) {
				return &nonRetriableError{err: fetchErr}
			}
			return &retryAfterError{err: fetchErr, delay: retryAfter(resp.Header.Get("Retry-After"))}
		}
		data, err = io.ReadAll(io.LimitReader(resp.Body, MaxResponseSize+1))
		if err == nil && len(data) > MaxResponseSize {
			return &nonRetriableError{err: fmt.Errorf("metadata exceeds %d bytes", MaxResponseSize)}
		}
		return err
	})
	return data, err
}

// FetchRedirectLocation reads a release endpoint without following its redirect,
// using the same offline and transient-failure policy as other metadata.
func FetchRedirectLocation(ctx context.Context, rawURL string) (string, error) {
	client := *HTTPClient()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	var location string
	err := retryTransfer(ctx, func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, rawURL, nil)
		if err != nil {
			return &nonRetriableError{err: err}
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close() //nolint:errcheck
		if resp.StatusCode >= 400 {
			return transferResponseError(resp, rawURL)
		}
		location = resp.Header.Get("Location")
		if resp.StatusCode < 300 || resp.StatusCode >= 400 || location == "" {
			return &nonRetriableError{err: fmt.Errorf("no redirect location from %s (HTTP %d)", rawURL, resp.StatusCode)}
		}
		return nil
	})
	return location, err
}

// nonRetriableError marks failures that another transfer cannot repair.
type nonRetriableError struct {
	err error
}

func (e *nonRetriableError) Error() string { return e.err.Error() }
func (e *nonRetriableError) Unwrap() error { return e.err }

func getMaxDownloadRetries() int {
	if s := os.Getenv(config.EnvMaxRetries); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n >= 0 {
			return n
		}
	}
	return 3
}

// retryTransfer owns the stopping and waiting policy shared by archives and
// metadata reads.
func retryTransfer(ctx context.Context, transfer func() error) error {
	maxRetries := getMaxDownloadRetries()
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if attempt > 0 {
			slog.Info("retrying download", "retry", attempt, "max_retries", maxRetries)
		}
		err := transfer()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var permanent *nonRetriableError
		if errors.As(err, &permanent) || attempt == maxRetries {
			return err
		}
		delay := 250 * time.Millisecond * time.Duration(1<<min(attempt, 5))
		var requested *retryAfterError
		if errors.As(err, &requested) && requested.delay > delay {
			delay = requested.delay
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

type retryAfterError struct {
	err   error
	delay time.Duration
}

func (e *retryAfterError) Error() string { return e.err.Error() }
func (e *retryAfterError) Unwrap() error { return e.err }

func retryAfter(value string) time.Duration {
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
		return time.Duration(min(seconds, 60)) * time.Second
	}
	if deadline, err := http.ParseTime(value); err == nil {
		return min(max(time.Until(deadline), 0), time.Minute)
	}
	return 0
}

type transferHTTPStatusError struct {
	status int
	url    string
}

func (e *transferHTTPStatusError) Error() string {
	return fmt.Sprintf("HTTP %d for %s", e.status, redactURL(e.url))
}

func (e *transferHTTPStatusError) Code() cjverr.ErrorCode { return cjverr.ErrorCodeHTTP }
func (e *transferHTTPStatusError) Details() map[string]any {
	return map[string]any{"status_code": e.status, "url": redactURL(e.url)}
}

func transferHTTPError(status int, url string) error {
	err := &transferHTTPStatusError{status: status, url: url}
	if isNonRetriableHTTPStatus(status) {
		return &nonRetriableError{err: err}
	}
	return err
}

func transferResponseError(resp *http.Response, url string) error {
	err := transferHTTPError(resp.StatusCode, url)
	if !isNonRetriableHTTPStatus(resp.StatusCode) {
		return &retryAfterError{err: err, delay: retryAfter(resp.Header.Get("Retry-After"))}
	}
	return err
}

func isNonRetriableHTTPStatus(statusCode int) bool {
	if statusCode < http.StatusBadRequest || statusCode >= http.StatusInternalServerError {
		return false
	}
	switch statusCode {
	case http.StatusRequestTimeout, http.StatusTooManyRequests:
		return false
	default:
		return true
	}
}
