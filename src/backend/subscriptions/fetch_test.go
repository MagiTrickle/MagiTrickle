package subscriptions

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFetchListFollowsRedirects(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/start":
			http.Redirect(w, r, "/next", http.StatusMovedPermanently)
		case "/next":
			http.Redirect(w, r, "/list", http.StatusFound)
		case "/list":
			_, _ = w.Write([]byte("example.com\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	list, err := FetchList(server.URL+"/start", "")
	if err != nil {
		t.Fatalf("FetchList returned error: %v", err)
	}
	if list != "example.com\n" {
		t.Fatalf("FetchList returned %q, want %q", list, "example.com\n")
	}
}

func TestFetchListRejectsTooManyRedirects(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/")
		if path == "" {
			path = "0"
		}
		if path == "6" {
			_, _ = w.Write([]byte("example.com\n"))
			return
		}
		next := byte(path[0]) + 1
		http.Redirect(w, r, "/"+string(next), http.StatusFound)
	}))
	defer server.Close()

	_, err := FetchList(server.URL+"/0", "")
	if err == nil || !strings.Contains(err.Error(), "too many redirects") {
		t.Fatalf("FetchList error = %v, want too many redirects", err)
	}
}

func TestFetchListRejectsRedirectLoop(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/one":
			http.Redirect(w, r, "/two", http.StatusFound)
		case "/two":
			http.Redirect(w, r, "/one", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	_, err := FetchList(server.URL+"/one", "")
	if err == nil || !strings.Contains(err.Error(), "redirect loop detected") {
		t.Fatalf("FetchList error = %v, want redirect loop detected", err)
	}
}

func TestFetchListThroughInterface(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("example.com\n"))
	}))
	defer server.Close()

	list, err := FetchList(server.URL, "lo")
	if err != nil {
		t.Fatalf("FetchList through lo returned error: %v", err)
	}
	if list != "example.com\n" {
		t.Fatalf("FetchList returned %q, want %q", list, "example.com\n")
	}
}

func TestFetchListRejectsUnknownInterface(t *testing.T) {
	_, err := FetchList("http://127.0.0.1:1/list", "mt-no-such0")
	if err == nil || !strings.Contains(err.Error(), "mt-no-such0") {
		t.Fatalf("FetchList error = %v, want an error naming the interface", err)
	}
}

func TestFetchStreamSizeLimitBoundary(t *testing.T) {
	const limit = 64
	payload := strings.Repeat("a", limit)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/exact":
			_, _ = io.WriteString(w, payload)
		case "/over":
			_, _ = io.WriteString(w, payload+"x")
		}
	}))
	defer server.Close()

	var got string
	if err := fetchStream(context.Background(), server.URL+"/exact", "", limit, func(r io.Reader) error {
		b, err := io.ReadAll(r)
		got = string(b)
		return err
	}); err != nil || got != payload {
		t.Fatalf("exact limit: err=%v len=%d, want nil and %d", err, len(got), limit)
	}

	err := fetchStream(context.Background(), server.URL+"/over", "", limit, func(r io.Reader) error {
		_, err := io.ReadAll(r)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("over limit: err=%v, want size limit error", err)
	}
}

func TestFetchAndRefreshRespectsContextCancel(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
	}))
	defer func() {
		close(release)
		server.Close()
	}()

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, _, err := FetchAndRefresh(ctx, server.URL, "", nil)
		errCh <- err
	}()

	<-started
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("FetchAndRefresh did not abort promptly on context cancellation")
	}
}

func TestFetchRejectsHTMLAndBinaryResponses(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/html":
			_, _ = w.Write([]byte("<!DOCTYPE html><html><body>404</body></html>"))
		case "/bom-html":
			_, _ = w.Write([]byte("\xef\xbb\xbf  \n<html>github page</html>"))
		case "/binary":
			_, _ = w.Write([]byte("example.com\n\x00binary"))
		case "/bom-ok":
			_, _ = w.Write([]byte("\xef\xbb\xbfexample.com\n"))
		}
	}))
	defer server.Close()

	for _, path := range []string{"/html", "/bom-html"} {
		if _, err := FetchList(server.URL+path, ""); !errors.Is(err, ErrHTMLResponse) {
			t.Errorf("FetchList(%s) err = %v, want ErrHTMLResponse", path, err)
		}
		if _, _, err := FetchAndRefresh(context.Background(), server.URL+path, "", nil); !errors.Is(err, ErrHTMLResponse) {
			t.Errorf("FetchAndRefresh(%s) err = %v, want ErrHTMLResponse", path, err)
		}
	}
	if _, err := FetchList(server.URL+"/binary", ""); !errors.Is(err, ErrBinaryResponse) {
		t.Errorf("FetchList(/binary) err = %v, want ErrBinaryResponse", err)
	}
	if _, _, err := FetchAndRefresh(context.Background(), server.URL+"/binary", "", nil); !errors.Is(err, ErrBinaryResponse) {
		t.Errorf("FetchAndRefresh(/binary) err = %v, want ErrBinaryResponse", err)
	}
	if _, err := FetchList(server.URL+"/bom-ok", ""); err != nil {
		t.Errorf("FetchList(/bom-ok) unexpected err = %v", err)
	}
}

func TestFetchListRejectsUnsupportedRedirectScheme(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "ftp://example.com/list.txt")
		w.WriteHeader(http.StatusFound)
	}))
	defer server.Close()

	_, err := FetchList(server.URL, "")
	if err == nil || !strings.Contains(err.Error(), "unsupported redirect url") {
		t.Fatalf("err = %v, want unsupported redirect url", err)
	}
}

func TestFetchListReportsTruncatedBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "example.com\n")
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
			}
		}
	}))
	defer server.Close()

	if _, err := FetchList(server.URL, ""); err == nil {
		t.Fatal("truncated body succeeded, want error")
	}
}
