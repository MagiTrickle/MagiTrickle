package v1

import (
	"context"
	"net/http"

	"magitrickle/api/utils"
	"magitrickle/api/v1/types"
	systemauth "magitrickle/utils/auth"

	"github.com/rs/zerolog/log"
)

type authUserKey struct{}

func authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		username, password, ok := r.BasicAuth()
		if !ok || username == "" || password == "" {
			writeUnauthorized(w)
			return
		}
		valid, err := systemauth.VerifyCredentials(username, password)
		if err != nil {
			log.Error().Err(err).Msg("failed to verify credentials")
			utils.WriteError(w, http.StatusInternalServerError, "auth check failed")
			return
		}
		if !valid {
			writeUnauthorized(w)
			return
		}

		ctx := context.WithValue(r.Context(), authUserKey{}, username)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func writeUnauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="MagiTrickle"`)
	utils.WriteError(w, http.StatusUnauthorized, "unauthorized")
}

func (h *Handler) AuthCheck(w http.ResponseWriter, r *http.Request) {
	user := ""
	if value := r.Context().Value(authUserKey{}); value != nil {
		if name, ok := value.(string); ok {
			user = name
		}
	}
	utils.WriteJson(w, http.StatusOK, types.AuthCheckRes{OK: true, User: user})
}
