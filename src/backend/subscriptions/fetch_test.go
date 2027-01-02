package subscriptions

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"magitrickle/models"
	"magitrickle/utils/intID"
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
		_, _, _, err := FetchAndRefresh(ctx, server.URL, "", nil, [32]byte{})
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

func TestFetchAndRefreshSkipsParseOnMatchingBodyHash(t *testing.T) {
	body := "alpha.example.com\nbeta.example.com\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, body)
	}))
	defer server.Close()

	// Cold fetch (zero expected hash) parses and returns SHA-256 of raw body.
	rules, hash, changed, err := FetchAndRefresh(context.Background(), server.URL, "", nil, [32]byte{})
	if err != nil {
		t.Fatalf("cold FetchAndRefresh: %v", err)
	}
	wantHash := sha256.Sum256([]byte(body))
	if hash != wantHash || !changed || len(rules) != 2 {
		t.Fatalf("cold fetch = (len=%d, hash=%x, changed=%v), want (2, %x, true)", len(rules), hash, changed, wantHash)
	}

	// Matching hash skips parsing and returns the existing slice untouched.
	sentinel := []*models.SubscriptionRule{
		{ID: intID.ID{9, 9, 9, 9}, Rule: "kept-without-reparse.example", Type: models.RuleTypeDomain, Enable: true},
	}
	got, gotHash, changed, err := FetchAndRefresh(context.Background(), server.URL, "", sentinel, wantHash)
	if err != nil {
		t.Fatalf("unchanged FetchAndRefresh: %v", err)
	}
	if changed || gotHash != wantHash || len(got) != 1 || got[0] != sentinel[0] {
		t.Fatalf("unchanged fetch did not skip parse: changed=%v hash=%x got=%+v", changed, gotHash, got)
	}

	// Changed body invalidates fast-path and parses the new content.
	body = "alpha.example.com\ngamma.example.com\n"
	got, gotHash, changed, err = FetchAndRefresh(context.Background(), server.URL, "", rules, wantHash)
	if err != nil {
		t.Fatalf("changed FetchAndRefresh: %v", err)
	}
	wantHash2 := sha256.Sum256([]byte(body))
	if !changed || gotHash != wantHash2 || len(got) != 2 || got[0] != rules[0] || got[1].Rule != "gamma.example.com" {
		t.Fatalf("changed fetch = (changed=%v, hash=%x, got=%+v)", changed, gotHash, got)
	}

	// Body larger than maxBodyHashBufBytes falls back to streaming parse while still computing full SHA-256.
	origLimit := maxBodyHashBufBytes
	maxBodyHashBufBytes = 16
	t.Cleanup(func() { maxBodyHashBufBytes = origLimit })
	got, gotHash, changed, err = FetchAndRefresh(context.Background(), server.URL, "", got, wantHash2)
	if err != nil {
		t.Fatalf("oversize streaming fallback: %v", err)
	}
	if changed || gotHash != wantHash2 || len(got) != 2 {
		t.Fatalf("oversize streaming fallback = (changed=%v, hash=%x, len=%d), want (false, %x, 2)", changed, gotHash, len(got), wantHash2)
	}
}
