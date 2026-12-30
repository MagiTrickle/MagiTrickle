package auth

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"magitrickle/app"
	"magitrickle/models"
)

type authTestApp struct {
	app.Main
	enabled bool
}

func (a authTestApp) Config() models.AppConfig {
	return models.AppConfig{
		HTTPWeb: models.AppConfigHTTPWeb{
			Auth: models.AppConfigAuth{Enabled: a.enabled},
		},
	}
}

func setupAuthTestEnv(t *testing.T) (shadowPath, passwdPath, stateDir string) {
	t.Helper()
	dir := t.TempDir()
	shadowPath = filepath.Join(dir, "shadow")
	passwdPath = filepath.Join(dir, "passwd")
	stateDir = filepath.Join(dir, "state")

	oldShadow, oldPasswd, oldSecretDir := shadowFile, passwdFile, secretDir
	shadowFile, passwdFile, secretDir = shadowPath, passwdPath, stateDir
	resetSecretCache()

	t.Cleanup(func() {
		shadowFile, passwdFile, secretDir = oldShadow, oldPasswd, oldSecretDir
		resetSecretCache()
	})
	return shadowPath, passwdPath, stateDir
}

func resetSecretCache() {
	secretOnce = sync.Once{}
	secretValue = nil
	secretErr = nil
}

func TestCryptPasswordVectors(t *testing.T) {
	// Official glibc / Ulrich Drepper test vectors for MD5 ($1$), SHA-256 ($5$), SHA-512 ($6$).
	cases := []struct {
		name     string
		password string
		salt     string
		want     string
	}{
		{
			name:     "md5 standard",
			password: "password",
			salt:     "$1$12345678$",
			want:     "$1$12345678$o2n/JiO/h5VviOInWJ4OQ/",
		},
		{
			name:     "sha256 default rounds",
			password: "Hello world!",
			salt:     "$5$saltstring",
			want:     "$5$saltstring$5B8vYYiY.CVt1RlTTf8KbXBH3hsxY/GNooZaBBGWEc5",
		},
		{
			name:     "sha256 custom rounds and long salt truncation",
			password: "This is just a test",
			salt:     "$5$rounds=5000$toolongsaltstring",
			want:     "$5$rounds=5000$toolongsaltstrin$Un/5jzAHMgOGZ5.mWJpuVolil07guHPvOW8mGRcvxa5",
		},
		{
			name:     "sha256 long password",
			password: "a very much longer text to encrypt.  This one even stretches over morethan one line.",
			salt:     "$5$rounds=1400$anotherlongsaltstring",
			want:     "$5$rounds=1400$anotherlongsalts$Rx.j8H.h8HjEDGomFU8bDkXm3XIUnzyxf12oP84Bnq1",
		},
		{
			name:     "sha512 default rounds",
			password: "Hello world!",
			salt:     "$6$saltstring",
			want:     "$6$saltstring$svn8UoSVapNtMuq1ukKS4tPQd8iKwSMHWjl/O817G3uBnIFNjnQJuesI68u4OTLiBFdcbYEdFCoEOfaS35inz1",
		},
		{
			name:     "sha512 long password",
			password: "a very much longer text to encrypt.  This one even stretches over morethan one line.",
			salt:     "$6$rounds=1400$anotherlongsaltstring",
			want:     "$6$rounds=1400$anotherlongsalts$POfYwTEok97VWcjxIiSOjiykti.o/pQs.wPvMxQ6Fm7I6IoYN3CmLs66x9t0oSwbtEW7o7UmJEiDwGqd8p4ur1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := cryptPassword(tc.password, tc.salt)
			if err != nil {
				t.Fatalf("cryptPassword failed: %v", err)
			}
			if got != tc.want {
				t.Fatalf("cryptPassword(%q, %q)\n got: %s\nwant: %s", tc.password, tc.salt, got, tc.want)
			}
			// Re-hashing with the full hash string must produce the identical hash (verifyPassword path).
			if !verifyPassword(tc.password, got) {
				t.Errorf("verifyPassword returned false for valid hash")
			}
			if verifyPassword(tc.password+"x", got) {
				t.Errorf("verifyPassword returned true for wrong password")
			}
		})
	}
}

func TestCryptMD5AndEdgeCases(t *testing.T) {
	// MD5-crypt: password longer than 16 bytes exercises the >16 loop, salt >8 bytes exercises truncation.
	h1, err := cryptPassword("a-long-password-over-16-bytes!", "$1$toolongsalt$ignored")
	if err != nil {
		t.Fatalf("md5Crypt: %v", err)
	}
	if !strings.HasPrefix(h1, "$1$toolongs$") {
		t.Fatalf("md5Crypt salt not truncated to 8 bytes: %q", h1)
	}
	if !verifyPassword("a-long-password-over-16-bytes!", h1) {
		t.Fatal("verifyPassword failed for MD5 hash")
	}

	// Standard OpenSSL/glibc MD5 vector: password "password", salt "12345678".
	gotMD5, err := cryptPassword("password", "$1$12345678$")
	if err != nil {
		t.Fatalf("md5 vector: %v", err)
	}
	const wantMD5 = "$1$12345678$o2n/JiO/h5VviOInWJ4OQ/"
	if gotMD5 != wantMD5 {
		t.Fatalf("md5 vector = %q, want %q", gotMD5, wantMD5)
	}

	// Rounds clamping: < shaRoundsMin clamps to 1000, > shaRoundsMax clamps to shaRoundsMax.
	salt, rounds, custom, err := extractSaltAndRounds(sha256Prefix, "$5$rounds=10$mysalt$hash")
	if err != nil || string(salt) != "mysalt" || rounds != shaRoundsMin || !custom {
		t.Fatalf("low rounds = (%q, %d, %v, %v)", salt, rounds, custom, err)
	}
	salt, rounds, custom, err = extractSaltAndRounds(sha256Prefix, "$5$rounds=999999999999$mysalt$hash")
	if err != nil || string(salt) != "mysalt" || rounds != shaRoundsMax || !custom {
		t.Fatalf("high rounds = (%q, %d, %v, %v)", salt, rounds, custom, err)
	}

	// Unsupported and malformed formats.
	for _, bad := range []string{
		"",
		"$2a$10$unsupported",
		"$5$rounds=abc$salt$",
		"$5$rounds=1000",
		"$6$rounds=bad$salt$",
	} {
		if _, err := cryptPassword("pass", bad); err == nil {
			t.Errorf("cryptPassword(%q) succeeded, want error", bad)
		}
		if verifyPassword("pass", bad) {
			t.Errorf("verifyPassword(%q) = true, want false", bad)
		}
	}

	if _, err := extractSalt(md5Prefix, "$5$abc$", 8); err == nil {
		t.Error("extractSalt accepted wrong prefix")
	}
	if _, err := md5Crypt("pass", "bad"); err == nil {
		t.Error("md5Crypt accepted bad salt")
	}
	if _, err := extractSalt("$1", "$1", 8); err == nil {
		t.Error("extractSalt accepted <3 parts")
	}
	if _, _, _, err := extractSaltAndRounds(sha256Prefix, "$6$abc$"); err == nil {
		t.Error("extractSaltAndRounds accepted wrong prefix")
	}
	if _, _, _, err := extractSaltAndRounds("$5", "$5"); err == nil {
		t.Error("extractSaltAndRounds accepted <3 parts")
	}
	if got := base64_24bit(nil); len(got) != 0 {
		t.Errorf("base64_24bit(nil) = %q, want empty", got)
	}
	if got := base64_24bit([]byte{1, 2}); len(got) != 3 {
		t.Errorf("base64_24bit(2 bytes) len = %d, want 3", len(got))
	}
	if got := base64_24bit([]byte{1}); len(got) != 2 {
		t.Errorf("base64_24bit(1 byte) len = %d, want 2", len(got))
	}
}

func TestJWTAndTokenVerification(t *testing.T) {
	setupAuthTestEnv(t)

	secret := []byte("super-secret-key")
	claims := jwtClaims{
		Sub: "root",
		Iss: jwtIssuer,
		Iat: time.Now().UTC().Unix(),
		Exp: time.Now().UTC().Add(time.Hour).Unix(),
	}
	tok, err := signJWT(jwtHeader{Alg: "HS256", Typ: "JWT"}, claims, secret)
	if err != nil {
		t.Fatalf("signJWT: %v", err)
	}
	got, err := parseAndVerifyJWT(tok, secret)
	if err != nil || got != claims {
		t.Fatalf("parseAndVerifyJWT = (%+v, %v), want %+v", got, err, claims)
	}
	if _, err := parseAndVerifyJWT(tok, []byte("wrong-secret")); err == nil {
		t.Error("parseAndVerifyJWT accepted wrong secret")
	}
	parts := strings.Split(tok, ".")
	tampered := parts[0] + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"admin"}`)) + "." + parts[2]
	if _, err := parseAndVerifyJWT(tampered, secret); err == nil {
		t.Error("parseAndVerifyJWT accepted tampered payload")
	}
	for _, bad := range []string{"not-a-jwt", "a.b", "a.b.c.d"} {
		if _, err := parseAndVerifyJWT(bad, secret); err == nil {
			t.Errorf("parseAndVerifyJWT(%q) succeeded", bad)
		}
		if _, err := parseJWTWithoutVerification(bad); err == nil {
			t.Errorf("parseJWTWithoutVerification(%q) succeeded", bad)
		}
	}
	if _, err := parseJWTWithoutVerification("hdr.!!!notbase64!!!.sig"); err == nil {
		t.Error("parseJWTWithoutVerification accepted invalid base64")
	}
	if _, err := parseJWTWithoutVerification("hdr." + base64.RawURLEncoding.EncodeToString([]byte("{bad")) + ".sig"); err == nil {
		t.Error("parseJWTWithoutVerification accepted invalid JSON")
	}

	// Token claims validation: subject mismatch, issuer mismatch, expired, and password hash rotation.
	hash := "$1$12345678$tRy4cXc3kmcfRZVj4iFXr/"
	appSecret, err := LoadAppSecret()
	if err != nil {
		t.Fatalf("LoadAppSecret: %v", err)
	}
	key := deriveSigningKey(appSecret, hash)

	if err := verifyToken(mustSign(t, jwtClaims{Sub: "other", Iss: jwtIssuer, Exp: time.Now().Add(time.Hour).Unix()}, key), "root", hash); err == nil {
		t.Error("verifyToken accepted subject mismatch")
	}
	if err := verifyToken(mustSign(t, jwtClaims{Sub: "root", Iss: "wrong", Exp: time.Now().Add(time.Hour).Unix()}, key), "root", hash); err == nil {
		t.Error("verifyToken accepted issuer mismatch")
	}
	if err := verifyToken(mustSign(t, jwtClaims{Sub: "root", Iss: jwtIssuer, Exp: time.Now().Add(-time.Second).Unix()}, key), "root", hash); err == nil {
		t.Error("verifyToken accepted expired token")
	}
	validTok, err := issueToken("root", hash)
	if err != nil {
		t.Fatalf("issueToken: %v", err)
	}
	if err := verifyToken(validTok, "root", hash); err != nil {
		t.Fatalf("verifyToken valid token failed: %v", err)
	}
	// Changing password hash must invalidate previously issued tokens.
	if err := verifyToken(validTok, "root", "$1$87654321$otherhash"); err == nil {
		t.Error("verifyToken accepted token after password hash changed")
	}
}

func mustSign(t *testing.T, claims jwtClaims, key []byte) string {
	t.Helper()
	tok, err := signJWT(jwtHeader{Alg: "HS256", Typ: "JWT"}, claims, key)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestLoadPasswordHashAndSecret(t *testing.T) {
	shadowPath, passwdPath, stateDir := setupAuthTestEnv(t)

	// Missing both shadow and passwd -> error.
	if _, err := loadPasswordHash("root"); err == nil {
		t.Fatal("expected error when neither shadow nor passwd exists")
	}

	// Fallback to passwd when shadow does not exist.
	passwdContent := strings.Join([]string{
		"",
		"# comment",
		"malformedline",
		"locked:*:0:0::/:/bin/sh",
		"nopass::0:0::/:/bin/sh",
		"shadowed:x:0:0::/:/bin/sh",
		"root:$1$12345678$tRy4cXc3kmcfRZVj4iFXr/:0:0:root:/root:/bin/sh",
	}, "\n")
	if err := os.WriteFile(passwdPath, []byte(passwdContent), 0o600); err != nil {
		t.Fatal(err)
	}
	if h, err := loadPasswordHash("root"); err != nil || h != "$1$12345678$tRy4cXc3kmcfRZVj4iFXr/" {
		t.Fatalf("passwd fallback = (%q, %v)", h, err)
	}
	for _, user := range []string{"locked", "nopass", "shadowed", "unknown"} {
		if _, err := loadPasswordHash(user); err == nil {
			t.Errorf("loadPasswordHash(%q) succeeded, want error", user)
		}
	}

	// Shadow takes precedence over passwd when present.
	shaHash, err := cryptPassword("secret", "$5$testsalt")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shadowPath, []byte("root:"+shaHash+":19000:0:99999:7:::\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if h, err := loadPasswordHash("root"); err != nil || h != shaHash {
		t.Fatalf("shadow load = (%q, %v), want %q", h, err, shaHash)
	}

	// Secret creation, persistence, and error cases.
	s1, err := LoadAppSecret()
	if err != nil || len(s1) != 32 {
		t.Fatalf("LoadAppSecret create = (%d bytes, %v)", len(s1), err)
	}
	resetSecretCache()
	s2, err := LoadAppSecret()
	if err != nil || !bytes.Equal(s1, s2) {
		t.Fatalf("LoadAppSecret reload did not match: %v", err)
	}

	// Empty secret file.
	secretPath := filepath.Join(stateDir, secretFileName)
	if err := os.WriteFile(secretPath, []byte("   \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	resetSecretCache()
	if _, err := LoadAppSecret(); err == nil {
		t.Error("LoadAppSecret accepted empty file")
	}

	// Corrupt base64 secret file.
	if err := os.WriteFile(secretPath, []byte("!!!not-base64!!!"), 0o600); err != nil {
		t.Fatal(err)
	}
	resetSecretCache()
	if _, err := LoadAppSecret(); err == nil {
		t.Error("LoadAppSecret accepted invalid base64")
	}

	// Unreadable secret path (directory instead of file).
	_ = os.Remove(secretPath)
	if err := os.Mkdir(secretPath, 0o700); err != nil {
		t.Fatal(err)
	}
	resetSecretCache()
	if _, err := LoadAppSecret(); err == nil {
		t.Error("LoadAppSecret accepted directory at secret path")
	}
	// issueToken & verifyToken propagate LoadAppSecret error.
	if _, err := issueToken("root", shaHash); err == nil {
		t.Error("issueToken ignored LoadAppSecret error")
	}
	if err := verifyToken("a.b.c", "root", shaHash); err == nil {
		t.Error("verifyToken ignored LoadAppSecret error")
	}

	// Secret dir creation error (parent is a regular file) & WriteFile error (dangling symlink to missing dir).
	blocker := filepath.Join(t.TempDir(), "file")
	_ = os.WriteFile(blocker, []byte("x"), 0o600)
	secretDir = filepath.Join(blocker, "nested")
	resetSecretCache()
	if _, err := LoadAppSecret(); err == nil {
		t.Error("LoadAppSecret succeeded when secretDir parent is a file")
	}
	danglingDir := t.TempDir()
	_ = os.Symlink(filepath.Join(danglingDir, "missing-subdir", "target"), filepath.Join(danglingDir, secretFileName))
	secretDir = danglingDir
	resetSecretCache()
	if _, err := LoadAppSecret(); err == nil {
		t.Error("LoadAppSecret succeeded through dangling symlink")
	}

	// Scanner error when shadow file has a line exceeding bufio.MaxScanTokenSize (64 KiB).
	if err := os.WriteFile(shadowPath, []byte("other:"+strings.Repeat("a", 70*1024)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadPasswordHash("root"); err == nil {
		t.Error("loadPasswordHash ignored scanner.Err()")
	}
}

func TestHandlersAndMiddleware(t *testing.T) {
	shadowPath, _, _ := setupAuthTestEnv(t)
	shaHash, err := cryptPassword("correct-horse", "$6$somesalt")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shadowPath, []byte("admin:"+shaHash+":19000:0:99999:7:::\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// StatusHandler reflects Enabled flag.
	for _, enabled := range []bool{false, true} {
		w := httptest.NewRecorder()
		StatusHandler(authTestApp{enabled: enabled}).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/auth", nil))
		var resp StatusResponse
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.Enabled != enabled {
			t.Fatalf("StatusHandler(enabled=%v) = %d %q", enabled, w.Code, w.Body.String())
		}
	}

	// LoginHandler when auth disabled -> 404.
	w := httptest.NewRecorder()
	LoginHandler(authTestApp{enabled: false}).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/auth", strings.NewReader(`{"login":"admin","password":"correct-horse"}`)))
	if w.Code != http.StatusNotFound {
		t.Fatalf("LoginHandler disabled = %d, want 404", w.Code)
	}

	loginHandler := LoginHandler(authTestApp{enabled: true})
	// Bad JSON & missing credentials -> 400.
	for _, body := range []string{"{bad", `{"login":"","password":"x"}`, `{"login":"admin","password":""}`} {
		w = httptest.NewRecorder()
		loginHandler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/auth", strings.NewReader(body)))
		if w.Code != http.StatusBadRequest {
			t.Errorf("LoginHandler(%s) = %d, want 400", body, w.Code)
		}
	}

	// Wrong password / unknown user -> 403.
	for _, body := range []string{`{"login":"admin","password":"wrong"}`, `{"login":"nobody","password":"correct-horse"}`} {
		w = httptest.NewRecorder()
		loginHandler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/auth", strings.NewReader(body)))
		if w.Code != http.StatusForbidden {
			t.Errorf("LoginHandler(%s) = %d, want 403", body, w.Code)
		}
	}

	// Authenticate empty creds error directly.
	if _, err := Authenticate("", "x"); err == nil {
		t.Error("Authenticate with empty login succeeded")
	}

	// Valid login -> 200 with JWT token.
	w = httptest.NewRecorder()
	loginHandler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/auth", strings.NewReader(`{"login":"admin","password":"correct-horse"}`)))
	var loginResp LoginResponse
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &loginResp) != nil || loginResp.Token == "" {
		t.Fatalf("valid login = %d %q", w.Code, w.Body.String())
	}

	// Middleware tests.
	protected := Middleware(authTestApp{enabled: true})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	emptySubTok := mustSign(t, jwtClaims{Sub: "", Iss: jwtIssuer, Exp: time.Now().Add(time.Hour).Unix()}, []byte("k"))
	unknownUserTok := mustSign(t, jwtClaims{Sub: "ghost", Iss: jwtIssuer, Exp: time.Now().Add(time.Hour).Unix()}, []byte("k"))
	badSigTok := mustSign(t, jwtClaims{Sub: "admin", Iss: jwtIssuer, Exp: time.Now().Add(time.Hour).Unix()}, []byte("wrong"))

	for _, authHeader := range []string{
		"",
		"Basic dXNlcjpwYXNz",
		"Bearer ",
		"Bearer not-a-jwt",
		"Bearer " + emptySubTok,
		"Bearer " + unknownUserTok,
		"Bearer " + badSigTok,
	} {
		w = httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/groups", nil)
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}
		protected.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("Middleware(%q) = %d, want 401", authHeader, w.Code)
		}
	}

	// Valid Bearer token passes through.
	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/groups", nil)
	req.Header.Set("Authorization", "Bearer "+loginResp.Token)
	protected.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("Middleware(valid) = %d, want 204", w.Code)
	}
}
