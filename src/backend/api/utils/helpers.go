package utils

import (
	"encoding/json"
	"fmt"
	"net/http"

	"magitrickle/api/types"
)

func WriteJson(w http.ResponseWriter, httpCode int, data interface{}) {
	sw := &statusWriter{w: w, code: httpCode}
	if err := json.NewEncoder(sw).Encode(data); err != nil && !sw.wrote {
		WriteError(w, http.StatusInternalServerError, err.Error())
	}
}

type statusWriter struct {
	w     http.ResponseWriter
	code  int
	wrote bool
}

func (s *statusWriter) Write(p []byte) (int, error) {
	if !s.wrote {
		s.wrote = true
		s.w.Header().Set("Content-Type", "application/json; charset=utf-8")
		s.w.WriteHeader(s.code)
	}
	return s.w.Write(p)
}

func WriteError(w http.ResponseWriter, httpCode int, e string) {
	WriteJson(w, httpCode, types.ErrorRes{Error: e})
}

func ReadJson[T any](r *http.Request) (T, error) {
	var req T
	err := json.NewDecoder(r.Body).Decode(&req)
	if err != nil {
		err = fmt.Errorf("failed to parse request: %w", err)
	}
	return req, err
}
