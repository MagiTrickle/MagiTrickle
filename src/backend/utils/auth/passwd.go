package auth

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/GehirnInc/crypt"
	_ "github.com/GehirnInc/crypt/apr1_crypt"
	_ "github.com/GehirnInc/crypt/md5_crypt"
	_ "github.com/GehirnInc/crypt/sha256_crypt"
	_ "github.com/GehirnInc/crypt/sha512_crypt"
)

var (
	ErrUserNotFound       = errors.New("user not found")
	ErrShadowEntryMissing = errors.New("shadow entry missing")
	ErrUnsupportedHash    = errors.New("unsupported password hash")
)

func VerifyCredentials(username, password string) (bool, error) {
	if username == "" || password == "" {
		return false, nil
	}
	hash, err := lookupPasswordHash(username)
	if err != nil {
		if errors.Is(err, ErrUserNotFound) || errors.Is(err, ErrShadowEntryMissing) {
			return false, nil
		}
		return false, err
	}
	if isLockedHash(hash) {
		return false, nil
	}
	if !crypt.IsHashSupported(hash) {
		return false, fmt.Errorf("%w: %s", ErrUnsupportedHash, hash)
	}
	crypter := crypt.NewFromHash(hash)
	if err := crypter.Verify(hash, []byte(password)); err != nil {
		if errors.Is(err, crypt.ErrKeyMismatch) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func lookupPasswordHash(username string) (string, error) {
	passwd, err := readColonFile("/etc/passwd")
	if err != nil {
		return "", err
	}
	hash, ok := passwd[username]
	if !ok {
		return "", ErrUserNotFound
	}
	if hash == "" {
		return "", nil
	}
	if needsShadow(hash) {
		shadow, err := readColonFile("/etc/shadow")
		if err != nil {
			return "", err
		}
		shadowHash, ok := shadow[username]
		if !ok {
			return "", ErrShadowEntryMissing
		}
		return shadowHash, nil
	}
	return hash, nil
}

func needsShadow(hash string) bool {
	return hash == "x" || hash == "*" || hash == "!"
}

func isLockedHash(hash string) bool {
	if hash == "" {
		return true
	}
	return strings.HasPrefix(hash, "!") || strings.HasPrefix(hash, "*")
}

func readColonFile(path string) (map[string]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	entries := make(map[string]string)
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, ":", 3)
		if len(parts) < 2 {
			continue
		}
		entries[parts[0]] = parts[1]
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}
