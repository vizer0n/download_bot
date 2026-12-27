package tiktok

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"strings"
	"time"

	"download_bot/pkg/interfaces"
)

const (
	pageRequestTimeout = 25 * time.Second
	assetTimeout       = 2 * time.Minute
	maxPageSize        = 8 << 20
	maxVideoSize       = 50 << 20
	maxThumbnailSize   = 10 << 20
	maxAudioSize       = 20 << 20
	fetchAttempts      = 3
	maxRedirects       = 5
)

// MediaKind describes which asset is being downloaded.
type MediaKind int

const (
	MediaVideo MediaKind = iota
	MediaAudio
	MediaImage
)

func (k MediaKind) maxSize() int64 {
	switch k {
	case MediaVideo:
		return maxVideoSize
	case MediaAudio:
		return maxAudioSize
	case MediaImage:
		return maxThumbnailSize
	default:
		return 0
	}
}

func (k MediaKind) accepts(contentType string) bool {
	contentType = strings.ToLower(strings.TrimSpace(contentType))
	switch k {
	case MediaVideo:
		return strings.HasPrefix(contentType, "video/")
	case MediaAudio:
		return strings.HasPrefix(contentType, "audio/")
	case MediaImage:
		return strings.HasPrefix(contentType, "image/")
	default:
		return false
	}
}

var pageHosts = []string{"tiktok.com"}

var mediaHosts = []string{
	"tiktok.com",
	"tiktokcdn.com",
	"tiktokcdn-eu.com",
	"tiktokcdn-us.com",
	"tiktokcdn-in.com",
	"tiktokv.com",
	"tiktokv.us",
	"tiktokw.us",
	"byteoversea.com",
	"ibytedtos.com",
	"ipstatp.com",
	"muscdn.com",
}

var (
	// ErrNotAllowedURL is returned for malformed URLs and hosts outside the allowlist.
	ErrNotAllowedURL = errors.New("tiktok: URL is not allowed")
	// ErrTooLarge is returned when a response exceeds the download limit.
	ErrTooLarge = errors.New("tiktok: media is too large")
	// ErrInvalidContent is returned when a response is not video, audio or an image.
	ErrInvalidContent = errors.New("tiktok: unexpected content type")
)

// HTTPStatusError is returned for non-2xx responses.
type HTTPStatusError struct {
	StatusCode int
	Status     string
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("tiktok: unexpected HTTP status %s", e.Status)
}

type TiktokService struct {
	Client *http.Client
	Name   string

	// extraHosts is only used by tests to allow an httptest server.
	extraHosts []string
	retryDelay time.Duration
}

func NewTiktokClient() *TiktokService {
	jar, _ := cookiejar.New(nil)
	s := &TiktokService{Name: "tiktok", retryDelay: time.Second}

	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	s.Client = &http.Client{
		Jar:           jar,
		Transport:     transport,
		CheckRedirect: s.checkRedirect,
	}
	return s
}

func (t *TiktokService) GetName() string {
	return t.Name
}

func (t *TiktokService) NewVideo(rawURL string) interfaces.VideoObject {
	return NewTiktokVideo(t, rawURL)
}

func (t *TiktokService) Match(rawURL string) bool {
	_, err := t.parseAllowedURL(rawURL, false)
	return err == nil
}

func (t *TiktokService) parseAllowedURL(rawURL string, media bool) (*url.URL, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" || strings.ContainsAny(rawURL, " \t\r\n") {
		return nil, fmt.Errorf("%w: malformed URL", ErrNotAllowedURL)
	}

	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotAllowedURL, err)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, fmt.Errorf("%w: unsupported scheme %q", ErrNotAllowedURL, u.Scheme)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w: credentials in URL are not allowed", ErrNotAllowedURL)
	}
	if u.Host == "" || u.Hostname() == "" {
		return nil, fmt.Errorf("%w: missing host", ErrNotAllowedURL)
	}

	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	extra := hostMatches(host, t.extraHosts)
	if !extra {
		if port := u.Port(); port != "" && port != "80" && port != "443" {
			return nil, fmt.Errorf("%w: unexpected port %q", ErrNotAllowedURL, port)
		}
		if !hostMatches(host, pageHosts) && !(media && hostMatches(host, mediaHosts)) {
			return nil, fmt.Errorf("%w: host %q is not allowed", ErrNotAllowedURL, u.Hostname())
		}
	}
	return u, nil
}

func hostMatches(host string, suffixes []string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, suffix := range suffixes {
		suffix = strings.ToLower(strings.TrimPrefix(suffix, "."))
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

func (t *TiktokService) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return fmt.Errorf("tiktok: stopped after %d redirects", len(via))
	}
	if _, err := t.parseAllowedURL(req.URL.String(), true); err != nil {
		return fmt.Errorf("tiktok: redirect blocked: %w", err)
	}
	return nil
}

func (t *TiktokService) newRequest(ctx context.Context, rawURL string, media bool) (*http.Request, error) {
	u, err := t.parseAllowedURL(rawURL, media)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("tiktok: create request: %w", err)
	}

	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36")
	req.Header.Set("Accept-Language", "ru-RU,ru;q=0.9,en-US;q=0.8")
	if media {
		req.Header.Set("Accept", "*/*")
		req.Header.Set("Referer", "https://www.tiktok.com/")
	} else {
		req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	}
	return req, nil
}

// FetchPage downloads a TikTok page with a size limit and retries transient errors.
func (t *TiktokService) FetchPage(ctx context.Context, rawURL string) ([]byte, error) {
	var lastErr error
	for attempt := 1; attempt <= fetchAttempts; attempt++ {
		data, err := t.fetchPageOnce(ctx, rawURL)
		if err == nil {
			return data, nil
		}
		lastErr = err
		if attempt == fetchAttempts || !isRetryable(err) {
			break
		}
		if err := waitRetry(ctx, t.retryDelay*time.Duration(attempt)); err != nil {
			return nil, err
		}
	}
	return nil, lastErr
}

func (t *TiktokService) fetchPageOnce(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := t.newRequest(ctx, rawURL, false)
	if err != nil {
		return nil, err
	}

	resp, err := t.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &HTTPStatusError{StatusCode: resp.StatusCode, Status: resp.Status}
	}
	if resp.ContentLength > maxPageSize {
		return nil, fmt.Errorf("%w: page is larger than %d bytes", ErrTooLarge, maxPageSize)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPageSize+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxPageSize {
		return nil, fmt.Errorf("%w: page is larger than %d bytes", ErrTooLarge, maxPageSize)
	}
	return body, nil
}

// Download saves a TikTok media asset to dst. Partial files are removed on error.
func (t *TiktokService) Download(ctx context.Context, rawURL, dst string, kind MediaKind) error {
	var lastErr error
	for attempt := 1; attempt <= fetchAttempts; attempt++ {
		err := t.downloadOnce(ctx, rawURL, dst, kind)
		if err == nil {
			return nil
		}
		lastErr = err
		if attempt == fetchAttempts || !isRetryable(err) {
			break
		}
		if err := waitRetry(ctx, t.retryDelay*time.Duration(attempt)); err != nil {
			return err
		}
	}
	return lastErr
}

func (t *TiktokService) downloadOnce(ctx context.Context, rawURL, dst string, kind MediaKind) (err error) {
	req, err := t.newRequest(ctx, rawURL, true)
	if err != nil {
		return err
	}

	resp, err := t.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &HTTPStatusError{StatusCode: resp.StatusCode, Status: resp.Status}
	}

	limit := kind.maxSize()
	if limit <= 0 {
		return fmt.Errorf("tiktok: unknown media kind %d", kind)
	}
	if resp.ContentLength > limit {
		return fmt.Errorf("%w: content length %d exceeds %d bytes", ErrTooLarge, resp.ContentLength, limit)
	}

	reader := bufio.NewReaderSize(resp.Body, 32*1024)
	head, peekErr := reader.Peek(512)
	if peekErr != nil && !errors.Is(peekErr, io.EOF) {
		return peekErr
	}
	if len(head) == 0 {
		return errors.New("tiktok: empty response body")
	}

	declaredType := normalizeMediaType(resp.Header.Get("Content-Type"))
	detectedType := http.DetectContentType(head)
	if !kind.accepts(declaredType) && !kind.accepts(detectedType) {
		return fmt.Errorf("%w: detected %q, declared %q", ErrInvalidContent, detectedType, declaredType)
	}

	file, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		closeErr := file.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(dst)
		}
	}()

	written, err := io.Copy(file, io.LimitReader(reader, limit+1))
	if err != nil {
		return fmt.Errorf("tiktok: read media body: %w", err)
	}
	if written > limit {
		return fmt.Errorf("%w: more than %d bytes", ErrTooLarge, limit)
	}
	return nil
}

func normalizeMediaType(value string) string {
	if i := strings.IndexByte(value, ';'); i >= 0 {
		value = value[:i]
	}
	return strings.ToLower(strings.TrimSpace(value))
}

func isRetryable(err error) bool {
	var statusErr *HTTPStatusError
	if errors.As(err, &statusErr) {
		return statusErr.StatusCode == http.StatusTooManyRequests || statusErr.StatusCode >= 500
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return false
	}
	if errors.Is(err, ErrNotAllowedURL) || errors.Is(err, ErrTooLarge) || errors.Is(err, ErrInvalidContent) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	return true
}

func waitRetry(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			return nil
		}
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
