package v1

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"

	"magitrickle/api/utils"
	"magitrickle/app"
	"magitrickle/models"
)

type DNSProxySettingsRequest struct {
	Settings *struct {
		InterceptAll     *bool     `json:"interceptAll"`
		InterceptExclude *[]string `json:"interceptExclude"`
	} `json:"settings"`
	Revision *string `json:"revision"`
}

type DNSProxySettingsError struct {
	models.DNSProxyStatus
	Error   string `json:"error"`
	Code    string `json:"code"`
	Applied bool   `json:"applied"`
}

// GetDNSProxySettings
//
// @Summary Read DNS proxy interception settings
// @Tags config
// @Produce json
// @Success 200 {object} models.DNSProxyStatus
// @Router /api/v1/system/dns/proxy [get]
func (h *Handler) GetDNSProxySettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	controller, ok := h.app.(app.DNSProxyController)
	if !ok {
		utils.WriteError(w, http.StatusNotFound, "DNS proxy settings are unavailable")
		return
	}
	utils.WriteJson(w, http.StatusOK, controller.DNSProxyStatus())
}

// PutDNSProxySettings
//
// @Summary Apply and save DNS proxy interception settings
// @Description Enables ordinary UDP/TCP port 53 interception on configured link interfaces. Does not intercept encrypted DNS. The current revision is required; apply errors restore the previous runtime, while PERSISTENCE_FAILED reports applied:true.
// @Tags config
// @Accept json
// @Produce json
// @Param json body DNSProxySettingsRequest true "Settings and current revision"
// @Success 200 {object} models.DNSProxyStatus
// @Failure 400 {object} DNSProxySettingsError
// @Failure 403 {object} types.ErrorRes
// @Failure 409 {object} DNSProxySettingsError
// @Failure 415 {object} types.ErrorRes
// @Failure 500 {object} DNSProxySettingsError
// @Failure 503 {object} DNSProxySettingsError
// @Router /api/v1/system/dns/proxy [put]
func (h *Handler) PutDNSProxySettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	controller, ok := h.app.(app.DNSProxyController)
	if !ok {
		utils.WriteError(w, http.StatusNotFound, "DNS proxy settings are unavailable")
		return
	}
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		utils.WriteError(w, http.StatusForbidden, "cross-site DNS settings requests are not allowed")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		utils.WriteError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var req DNSProxySettingsRequest
	err = decoder.Decode(&req)
	if err == nil {
		var extra any
		if decoder.Decode(&extra) != io.EOF {
			err = errors.New("expected exactly one JSON object")
		}
	}
	if err == nil && (req.Settings == nil || req.Settings.InterceptAll == nil || req.Settings.InterceptExclude == nil || req.Revision == nil || *req.Revision == "") {
		err = errors.New("settings.interceptAll, settings.interceptExclude and revision are required")
	}
	if err != nil {
		utils.WriteJson(w, http.StatusBadRequest, DNSProxySettingsError{DNSProxyStatus: controller.DNSProxyStatus(), Code: "INVALID_SETTINGS", Error: err.Error()})
		return
	}
	status, err := controller.SetDNSProxySettings(r.Context(), models.DNSProxyInterceptionSettings{
		InterceptAll: *req.Settings.InterceptAll, InterceptExclude: *req.Settings.InterceptExclude,
	}, *req.Revision)
	if err == nil {
		utils.WriteJson(w, http.StatusOK, status)
		return
	}
	response := DNSProxySettingsError{DNSProxyStatus: status, Error: err.Error(), Code: "APPLY_FAILED"}
	code := http.StatusInternalServerError
	var applyErr *app.DNSProxyApplyError
	switch {
	case errors.Is(err, app.ErrDNSProxyInvalid):
		code, response.Code = http.StatusBadRequest, "INVALID_SETTINGS"
	case errors.Is(err, app.ErrDNSProxyRevision):
		code, response.Code = http.StatusConflict, "REVISION_CONFLICT"
	case errors.Is(err, app.ErrDNSProxyBusy):
		code, response.Code = http.StatusServiceUnavailable, "BUSY"
	case errors.As(err, &applyErr):
		response.Code, response.Applied = applyErr.Code, applyErr.Applied
	}
	utils.WriteJson(w, code, response)
}
