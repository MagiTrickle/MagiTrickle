//go:build !entware_kn

package v1

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"magitrickle/app"
)

type stubApp struct{ app.Main }

func TestKeeneticPolicyEndpointsAbsentWithoutBuildTag(t *testing.T) {
	router := NewRouter(stubApp{})
	for _, tc := range [][2]string{
		{http.MethodGet, "/keenetic/policies"},
		{http.MethodGet, "/keenetic/clients"},
		{http.MethodGet, "/keenetic/policy"},
		{http.MethodPut, "/keenetic/policy"},
		{http.MethodGet, "/keenetic/token"},
		{http.MethodPut, "/keenetic/token"},
		{http.MethodDelete, "/keenetic/token"},
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(tc[0], tc[1], nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404", tc[0], tc[1], rec.Code)
		}
	}
}
