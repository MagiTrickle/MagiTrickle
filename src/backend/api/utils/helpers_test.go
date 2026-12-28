package utils

import (
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHelpers(t *testing.T) {
	// WriteJson success
	w := httptest.NewRecorder()
	WriteJson(w, http.StatusCreated, map[string]string{"ok": "yes"})
	if w.Code != http.StatusCreated || !strings.Contains(w.Body.String(), `"ok":"yes"`) || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("WriteJson = %d %q", w.Code, w.Body.String())
	}

	// WriteJson marshal failure falls back to 500 JSON error
	w = httptest.NewRecorder()
	WriteJson(w, http.StatusOK, math.NaN())
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), `"error":`) {
		t.Fatalf("WriteJson(NaN) = %d %q, want 500 error", w.Code, w.Body.String())
	}

	// WriteError
	w = httptest.NewRecorder()
	WriteError(w, http.StatusBadRequest, "bad input")
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "bad input") {
		t.Fatalf("WriteError = %d %q", w.Code, w.Body.String())
	}

	// ReadJson success & error
	type sample struct {
		A int `json:"a"`
	}
	got, err := ReadJson[sample](httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"a":42}`)))
	if err != nil || got.A != 42 {
		t.Fatalf("ReadJson valid = (%+v, %v)", got, err)
	}
	if _, err := ReadJson[sample](httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{bad`))); err == nil {
		t.Fatal("ReadJson invalid succeeded")
	}
}
