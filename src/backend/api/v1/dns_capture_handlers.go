package v1

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"

	"magitrickle/api/utils"
	"magitrickle/api/v1/types"
	"magitrickle/utils/dnsJournal"
)

// GetDNSCapture возвращает состояние записи, не запуская её.
//
//	@Summary	Состояние записи DNS-запросов
//	@Tags		dns
//	@Produce	json
//	@Success	200	{object}	types.DNSCaptureRes
//	@Failure	503	{object}	types.ErrorRes
//	@Router		/api/v1/system/dns/capture [get]
func (h *Handler) GetDNSCapture(w http.ResponseWriter, r *http.Request) {
	journal := h.app.DNSJournal()
	if journal == nil {
		utils.WriteError(w, http.StatusServiceUnavailable, "DNS journal unavailable")
		return
	}
	writeDNSCapture(w, journal.Stats(), false)
}

// SetDNSCapture включает или останавливает запись для всех пользователей.
//
//	@Summary		Изменить состояние записи DNS-запросов
//	@Description	Запись выключена при запуске службы. История занимает до 1 МиБ оперативной памяти. Остановка освобождает буфер истории.
//	@Tags			dns
//	@Accept			json
//	@Produce		json
//	@Param			json	body		types.DNSCaptureReq	true	"Новое состояние записи"
//	@Success		200		{object}	types.DNSCaptureRes
//	@Failure		400		{object}	types.ErrorRes
//	@Failure		503		{object}	types.ErrorRes
//	@Router			/api/v1/system/dns/capture [put]
func (h *Handler) SetDNSCapture(w http.ResponseWriter, r *http.Request) {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		utils.WriteError(w, http.StatusBadRequest, "Expected same-origin JSON request")
		return
	}
	req, ok := readDNSCapture(http.MaxBytesReader(w, r.Body, 1024))
	if !ok {
		utils.WriteError(w, http.StatusBadRequest, "Expected a single boolean enabled field")
		return
	}
	journal := h.app.DNSJournal()
	if journal == nil {
		utils.WriteError(w, http.StatusServiceUnavailable, "DNS journal unavailable")
		return
	}
	writeDNSCapture(w, journal.SetRecording(req.Enabled), false)
}

// Ключ должен встретиться ровно один раз: ни пустой объект, ни повторный
// enabled не должны случайно включить запись или стереть историю.
func readDNSCapture(r io.Reader) (types.DNSCaptureReq, bool) {
	decoder := json.NewDecoder(r)
	var req types.DNSCaptureReq
	for _, want := range []json.Token{json.Delim('{'), "enabled"} {
		if got, err := decoder.Token(); err != nil || got != want {
			return req, false
		}
	}
	value, err := decoder.Token()
	enabled, ok := value.(bool)
	if err != nil || !ok {
		return req, false
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return req, false
	}
	if _, err := decoder.Token(); err != io.EOF {
		return req, false
	}
	req.Enabled = enabled
	return req, true
}

// ClearDNSQueries очищает историю для всех клиентов без остановки записи.
//
//	@Summary	Очистить историю DNS-запросов
//	@Tags		dns
//	@Produce	json
//	@Success	200	{object}	types.DNSCaptureRes
//	@Failure	400	{object}	types.ErrorRes
//	@Failure	503	{object}	types.ErrorRes
//	@Router		/api/v1/system/dns/queries [delete]
func (h *Handler) ClearDNSQueries(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		utils.WriteError(w, http.StatusBadRequest, "Expected same-origin request")
		return
	}
	journal := h.app.DNSJournal()
	if journal == nil {
		utils.WriteError(w, http.StatusServiceUnavailable, "DNS journal unavailable")
		return
	}
	writeDNSCapture(w, journal.Clear(), true)
}

func dnsCaptureStatus(state dnsJournal.State) types.DNSCaptureRes {
	return types.DNSCaptureRes{
		Enabled:     state.Enabled,
		Capacity:    state.Capacity,
		Count:       state.Count,
		MemoryLimit: dnsJournal.MemoryLimit,
		MemoryUsed:  state.MemoryUsed,
		Dropped:     state.Dropped,
	}
}

func writeDNSCapture(w http.ResponseWriter, state dnsJournal.State, cleared bool) {
	w.Header().Set("Cache-Control", "no-store")
	result := dnsCaptureStatus(state)
	result.Cleared = cleared
	utils.WriteJson(w, http.StatusOK, result)
}
