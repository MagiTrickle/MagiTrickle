package subscriptions

import (
	"bytes"
	"context"
	"crypto/sha256"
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

const (
	fetchTimeout      = 15 * time.Second
	maxFetchRedirects = 5
)

// maxBodyHashBufBytes ограничивает буфер в памяти при проверке совпадения SHA-256
// до разбора: списки крупнее этого порога читаются потоково, чтобы не раздувать RSS.
var maxBodyHashBufBytes int64 = 4 * 1024 * 1024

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

// FetchAndRefresh скачивает список по URL и обновляет правила подписки.
// Если передан ненулевой expectedBodyHash и SHA-256 скачанного тела с ним
// совпадает, разбор пропускается и возвращаются прежние правила без изменений.
func FetchAndRefresh(ctx context.Context, rawURL, iface string, existing []*models.SubscriptionRule, expectedBodyHash [32]byte, overrides ...[]models.SubscriptionOverride) (refreshed []*models.SubscriptionRule, bodyHash [32]byte, changed bool, err error) {
	var ov []models.SubscriptionOverride
	if len(overrides) > 0 {
		ov = overrides[0]
	}
	err = fetchStream(ctx, rawURL, iface, maxFetchBytes, func(r io.Reader) error {
		streamParse := func(src io.Reader) error {
			h := sha256.New()
			var parseErr error
			refreshed, changed, parseErr = parseAndRefresh(io.TeeReader(src, h), existing, ov)
			if parseErr != nil {
				return parseErr
			}
			h.Sum(bodyHash[:0])
			return nil
		}
		if expectedBodyHash == ([32]byte{}) {
			return streamParse(r)
		}

		prefix, readErr := io.ReadAll(io.LimitReader(r, maxBodyHashBufBytes+1))
		if readErr != nil {
			return readErr
		}
		if int64(len(prefix)) > maxBodyHashBufBytes {
			return streamParse(io.MultiReader(bytes.NewReader(prefix), r))
		}
		bodyHash = sha256.Sum256(prefix)
		if bodyHash == expectedBodyHash {
			refreshed = existing
			changed = false
			return nil
		}
		var parseErr error
		refreshed, changed, parseErr = parseAndRefresh(bytes.NewReader(prefix), existing, ov)
		return parseErr
	})
	return refreshed, bodyHash, changed, err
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
		if err := consume(limited); err != nil {
			return err
		}
		if limited.N == 0 {
			return fmt.Errorf("subscription list exceeds %d bytes", maxBytes)
		}
		return nil
	}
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
