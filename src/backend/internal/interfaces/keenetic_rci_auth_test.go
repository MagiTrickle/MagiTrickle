//go:build entware_kn

package interfaces

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"magitrickle/constant"
)

func TestKeeneticRCITokenTransport(t *testing.T) {
	var seenHeaders []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenHeaders = append(seenHeaders, r.Method+" "+r.URL.Path+"="+r.Header.Get(keeneticRCITokenHeader))
		switch r.URL.Path {
		case "/rci/show/ip/policy":
			_, _ = w.Write([]byte(`{"Policy0":{"description":"VPN","mark":"ffffd00"}}`))
		case "/rci/show/interface":
			_ = json.NewEncoder(w).Encode(map[string]keeneticInterfaceMeta{
				"Wireguard0": {Description: "Home VPN"},
			})
		case "/rci/":
			_ = json.NewEncoder(w).Encode([]map[string]map[string]map[string]string{
				{"show": {"interface": {"system-name": "nwg0"}}},
			})
		}
	}))
	defer server.Close()

	tokenPath := filepath.Join(t.TempDir(), "keenetic-rci.token")
	api := &KeeneticRouterSpecificAPI{
		BaseURL:   server.URL,
		Client:    server.Client(),
		TokenPath: tokenPath,
	}

	// 1. No token file -> requests are sent without X-NDMA-TKN.
	if api.HasToken() {
		t.Fatal("HasToken = true before setting token")
	}
	if _, err := api.GetPolicies(context.Background()); err != nil {
		t.Fatalf("GetPolicies without token: %v", err)
	}
	if seenHeaders[0] != "GET /rci/show/ip/policy=" {
		t.Fatalf("unexpected header without token: %q", seenHeaders[0])
	}

	// 2. SetToken persists token and attaches X-NDMA-TKN to all RCI calls.
	seenHeaders = nil
	if err := api.SetToken("fixture-token-1\r\n"); err != nil {
		t.Fatalf("SetToken: %v", err)
	}
	if !api.HasToken() {
		t.Fatal("HasToken = false after SetToken")
	}
	if _, err := api.GetPolicies(context.Background()); err != nil {
		t.Fatalf("GetPolicies with token: %v", err)
	}
	if aliases, err := api.GetIfaceAliases(); err != nil || aliases["nwg0"] != "Home VPN" {
		t.Fatalf("GetIfaceAliases with token = %v, %v", aliases, err)
	}
	want := []string{
		"GET /rci/show/ip/policy=fixture-token-1",
		"GET /rci/show/interface=fixture-token-1",
		"POST /rci/=fixture-token-1",
	}
	if strings.Join(seenHeaders, "\n") != strings.Join(want, "\n") {
		t.Fatalf("headers = %v, want %v", seenHeaders, want)
	}

	// 3. DeleteToken removes file and reverts to unauthenticated requests.
	seenHeaders = nil
	if err := api.DeleteToken(); err != nil {
		t.Fatalf("DeleteToken: %v", err)
	}
	if api.HasToken() {
		t.Fatal("HasToken = true after DeleteToken")
	}
	if _, err := api.GetPolicies(context.Background()); err != nil {
		t.Fatalf("GetPolicies after delete: %v", err)
	}
	if seenHeaders[0] != "GET /rci/show/ip/policy=" {
		t.Fatalf("unexpected header after delete: %q", seenHeaders[0])
	}
}

func TestKeeneticRCITokenValidation(t *testing.T) {
	tokenPath := filepath.Join(t.TempDir(), "keenetic-rci.token")
	api := &KeeneticRouterSpecificAPI{TokenPath: tokenPath}

	for _, bad := range []string{
		"",
		"\n",
		"tok\r",
		"tok\n\n",
		"tok en",
		"tok\x00en",
		"токен",
		strings.Repeat("a", keeneticRCITokenMaxBytes+1),
	} {
		if err := api.SetToken(bad); !errors.Is(err, ErrInvalidKeeneticRCIToken) {
			t.Errorf("SetToken(%q) = %v, want ErrInvalidKeeneticRCIToken", bad, err)
		}
	}

	// Corrupted file on disk fails before sending a request.
	if err := os.WriteFile(tokenPath, []byte("bad token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := api.GetPolicies(context.Background()); !errors.Is(err, ErrInvalidKeeneticRCIToken) {
		t.Fatalf("GetPolicies with invalid file = %v, want ErrInvalidKeeneticRCIToken", err)
	}
}

func TestKeeneticRCITokenWireHeaderCasing(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	rawHeaderCh := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		var lines []string
		for {
			line, err := r.ReadString('\n')
			if err != nil || line == "\r\n" {
				break
			}
			lines = append(lines, line)
		}
		rawHeaderCh <- strings.Join(lines, "")
		_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n{}"))
	}()

	tokenPath := filepath.Join(t.TempDir(), "keenetic-rci.token")
	api := &KeeneticRouterSpecificAPI{
		BaseURL:   "http://" + ln.Addr().String(),
		TokenPath: tokenPath,
	}
	if err := api.SetToken("wire-case-token"); err != nil {
		t.Fatal(err)
	}
	if _, err := api.GetPolicies(context.Background()); err != nil {
		t.Fatalf("GetPolicies: %v", err)
	}
	rawHeaders := <-rawHeaderCh
	if !strings.Contains(rawHeaders, "X-NDMA-TKN: wire-case-token\r\n") {
		t.Fatalf("wire headers missing exact X-NDMA-TKN header:\n%s", rawHeaders)
	}
	wantUA := "User-Agent: MagiTrickle/" + constant.Version + " (opkg)\r\n"
	if !strings.Contains(rawHeaders, wantUA) {
		t.Fatalf("wire headers missing %q:\n%s", wantUA, rawHeaders)
	}
}
