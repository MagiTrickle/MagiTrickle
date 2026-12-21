package utils

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWriteJson(t *testing.T) {
	w := httptest.NewRecorder()
	WriteJson(w, http.StatusCreated, map[string]string{"status": "ok"})

	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusCreated)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Fatalf("Content-Type = %q", ct)
	}
	var got map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal body %q: %v", w.Body.String(), err)
	}
	if got["status"] != "ok" {
		t.Fatalf("body = %v, want status=ok", got)
	}
}

func TestWriteJsonMarshalErrorReturns500(t *testing.T) {
	w := httptest.NewRecorder()
	WriteJson(w, http.StatusOK, make(chan int))

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusInternalServerError)
	}
	var got map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal error body %q: %v", w.Body.String(), err)
	}
	if got["error"] == "" {
		t.Fatalf("expected error message in %q", w.Body.String())
	}
}
