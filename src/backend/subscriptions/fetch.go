package subscriptions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"syscall"
	"time"

	"magitrickle/models"

	"golang.org/x/sys/unix"
)

var (
	ErrBinaryResponse = errors.New("subscription response looks like binary data")
	ErrHTMLResponse   = errors.New("subscription response looks like HTML, not a domain list (for GitHub, use the raw file URL)")
)

const (
	fetchTimeout      = 15 * time.Second
	maxFetchRedirects = 5
)

// FetchList скачивает список по URL. Непустой iface привязывает соединения
// к этому интерфейсу (SO_BINDTODEVICE, как curl --interface); имя хоста при
// этом разрешается как обычно, через системный DNS.
func FetchList(rawURL, iface string) (string, error) {
	var data []byte
	err := fetchStream(context.Background(), rawURL, iface, maxFetchBytes, func(r io.Reader) error {
		var readErr error
		data, readErr = io.ReadAll(r)
		return readErr
	})
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// FetchAndRefresh скачивает список по URL и потоково обновляет правила подписки.
func FetchAndRefresh(ctx context.Context, rawURL, iface string, existing []*models.SubscriptionRule) (refreshed []*models.SubscriptionRule, changed bool, err error) {
	err = fetchStream(ctx, rawURL, iface, maxFetchBytes, func(r io.Reader) error {
		var parseErr error
		refreshed, changed, parseErr = parseAndRefresh(r, existing)
		return parseErr
	})
	return refreshed, changed, err
}

func fetchStream(ctx context.Context, rawURL, iface string, maxBytes int64, consume func(io.Reader) error) error {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return fmt.Errorf("invalid url")
	}
	if !isSupportedFetchURL(parsed) {
		return fmt.Errorf("unsupported url scheme")
	}

	transport, err := fetchTransport(iface)
	if err != nil {
		return err
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport: transport,
		Timeout:   fetchTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	visited := map[string]struct{}{parsed.String(): {}}

	for redirects := 0; ; redirects++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}

		if resp.StatusCode == http.StatusMovedPermanently || resp.StatusCode == http.StatusFound {
			location, err := resp.Location()
			resp.Body.Close()
			if err != nil {
				return fmt.Errorf("bad redirect location: %w", err)
			}
			if !location.IsAbs() {
				location = parsed.ResolveReference(location)
			}
			if !isSupportedFetchURL(location) {
				return fmt.Errorf("unsupported redirect url")
			}
			if _, exists := visited[location.String()]; exists {
				return fmt.Errorf("redirect loop detected")
			}
			if redirects >= maxFetchRedirects {
				return fmt.Errorf("too many redirects")
			}
			visited[location.String()] = struct{}{}
			parsed = location
			continue
		}

		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("bad response status: %d", resp.StatusCode)
		}

		limited := &io.LimitedReader{R: resp.Body, N: maxBytes + 1}
		if err := consume(&validateListReader{r: limited}); err != nil {
			return err
		}
		if limited.N == 0 {
			return fmt.Errorf("subscription list exceeds %d bytes", maxBytes)
		}
		return nil
	}
}

// validateListReader rejects binary (NUL-containing) payloads and HTML pages
// (leading '<' after an optional UTF-8 BOM and ASCII whitespace) while streaming.
type validateListReader struct {
	r      io.Reader
	done   bool
	bomIdx uint8 // 0..2 matching "\xef\xbb\xbf", 3 = past BOM check
}

func (v *validateListReader) Read(p []byte) (int, error) {
	n, err := v.r.Read(p)
	if n == 0 {
		return 0, err
	}
	chunk := p[:n]
	if bytes.IndexByte(chunk, 0) >= 0 {
		return 0, ErrBinaryResponse
	}
	if !v.done {
		const utf8BOM = "\xef\xbb\xbf"
		for _, b := range chunk {
			if v.bomIdx < 3 {
				if b == utf8BOM[v.bomIdx] {
					v.bomIdx++
					continue
				}
				if v.bomIdx > 0 {
					v.done = true
					break
				}
				v.bomIdx = 3
			}
			if b == ' ' || b == '\t' || b == '\r' || b == '\n' {
				continue
			}
			v.done = true
			if b == '<' {
				return 0, ErrHTMLResponse
			}
			break
		}
	}
	return n, err
}

func isSupportedFetchURL(parsed *url.URL) bool {
	return parsed != nil && parsed.Host != "" && (parsed.Scheme == "http" || parsed.Scheme == "https")
}

func fetchTransport(iface string) (*http.Transport, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if iface == "" {
		return transport, nil
	}
	if _, err := net.InterfaceByName(iface); err != nil {
		return nil, fmt.Errorf("interface %s: %w", iface, err)
	}
	dialer := &net.Dialer{
		Timeout:   fetchTimeout,
		KeepAlive: 30 * time.Second,
		Control: func(network, address string, conn syscall.RawConn) error {
			var bindErr error
			if err := conn.Control(func(fd uintptr) {
				bindErr = unix.BindToDevice(int(fd), iface)
			}); err != nil {
				return err
			}
			if bindErr != nil {
				return fmt.Errorf("bind to interface %s: %w", iface, bindErr)
			}
			return nil
		},
	}
	transport.DialContext = dialer.DialContext
	return transport, nil
}
