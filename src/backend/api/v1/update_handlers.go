package v1

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"magitrickle/api/utils"
	"magitrickle/updater"
)

// GetUpdateInfo
//
//	@Summary		Получить информацию об установленной сборке
//	@Description	Возвращает текущую версию, ревизию, суффикс пакета и возможность обновления из WebUI
//	@Tags			system
//	@Produce		json
//	@Success		200	{object}	updater.Info
//	@Router			/api/v1/system/update [get]
func (h *Handler) GetUpdateInfo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	utils.WriteJson(w, http.StatusOK, h.app.Updater().Info())
}

// GetUpdateStatus
//
//	@Summary		Получить статус обновления
//	@Description	Возвращает текущую стадию или сохранённый результат обновления
//	@Tags			system
//	@Produce		json
//	@Success		200	{object}	updater.Status
//	@Failure		500	{object}	types.ErrorRes
//	@Router			/api/v1/system/update/status [get]
func (h *Handler) GetUpdateStatus(w http.ResponseWriter, r *http.Request) {
	status, err := h.app.Updater().Status()
	if err != nil {
		utils.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	utils.WriteJson(w, http.StatusOK, status)
}

// InstallUpdate
//
//	@Summary		Запустить установку обновления
//	@Description	Проверяет релиз на GitHub, скачивает и устанавливает пакет
//	@Tags			system
//	@Accept			json
//	@Produce		json
//	@Param			json	body		updater.InstallRequest	true	"Параметры релиза"
//	@Success		202		{object}	updater.Status
//	@Failure		400		{object}	types.ErrorRes
//	@Failure		403		{object}	types.ErrorRes
//	@Failure		409		{object}	types.ErrorRes
//	@Failure		500		{object}	types.ErrorRes
//	@Router			/api/v1/system/update/install [post]
func (h *Handler) InstallUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" ||
		!strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		utils.WriteError(w, http.StatusBadRequest, "Expected same-origin JSON request")
		return
	}
	var req updater.InstallRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		utils.WriteError(w, http.StatusBadRequest, "Invalid or non-newer release")
		return
	}
	status, code, errMsg := h.app.Updater().StartInstall(req, h.app.SaveConfig)
	if errMsg != "" {
		utils.WriteError(w, code, errMsg)
		return
	}
	utils.WriteJson(w, code, status)
}
