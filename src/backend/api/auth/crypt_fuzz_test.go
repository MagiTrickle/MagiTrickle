package auth

import (
	"strings"
	"testing"
)

func FuzzCryptPassword(f *testing.F) {
	f.Add("secret", "$1$salt1234$hash")
	f.Add("secret", "$5$salt1234$hash")
	f.Add("secret", "$6$rounds=1000$salt1234$hash")
	f.Add("", "$5$rounds=0$s$")
	f.Add("pw", "$6$rounds=bad$s$")
	f.Add("pw", "$1$")
	f.Add("pw", "plain")

	f.Fuzz(func(t *testing.T, password, salt string) {
		if len(password) > 256 || len(salt) > 256 {
			return
		}
		// Cap custom rounds so fuzzing does not spend seconds hashing a single input.
		if strings.Contains(salt, "rounds=") {
			if _, rounds, _, err := extractSaltAndRounds(salt[:3], salt); err == nil && rounds > 2000 {
				return
			}
		}
		_, _ = cryptPassword(password, salt)
	})
}
