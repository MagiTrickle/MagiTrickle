package v1

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"magitrickle/app"
	"magitrickle/models"
)

type settingsStub struct {
	app.Main
	settings models.Settings
	fail     bool
}

func (s *settingsStub) Settings() models.Settings { return s.settings }
func (s *settingsStub) UpdateSettings(v models.Settings) error {
	if s.fail {
		return errors.New("disk unavailable")
	}
	s.settings = v
	return nil
}
func TestSettingsAPI(t *testing.T) {
	a := &settingsStub{settings: models.Settings{InterfacePriorities: []string{}}}
	router := NewRouter(a)
	for _, tc := range []struct {
		method, body string
		code         int
	}{
		{"GET", "", 200},
		{"PUT", `{"interfacePriorities":["wg0","nwg0"]}`, 200},
		{"PUT", `{"interfacePriorities":["wg0","wg0"]}`, 400},
		{"PUT", `{"interfacePriorities":["blackhole"]}`, 400},
		{"PUT", `not json`, 400},
		{"PUT", `{}`, 400},
		{"PUT", `{"interfacePriorities":null}`, 400},
	} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(tc.method, "/settings", strings.NewReader(tc.body)))
		if response.Code != tc.code {
			t.Fatalf("%s %s: %d %s", tc.method, tc.body, response.Code, response.Body.String())
		}
	}
	if strings.Join(a.settings.InterfacePriorities, ",") != "wg0,nwg0" {
		t.Fatal("invalid input changed settings")
	}
	a.fail = true
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest("PUT", "/settings", strings.NewReader(`{"interfacePriorities":[]}`)))
	if response.Code != 500 {
		t.Fatal(response.Code)
	}
}
