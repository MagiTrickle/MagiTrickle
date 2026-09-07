package v1

import (
	"net/http"

	"magitrickle/api/utils"
	"magitrickle/models"
)

func (h *Handler) GetSettings(w http.ResponseWriter, r *http.Request) {
	a := h.app
	utils.WriteJson(w, http.StatusOK, a.Settings())
}

func (h *Handler) PutSettings(w http.ResponseWriter, r *http.Request) {
	request, err := utils.ReadJson[struct {
		InterfacePriorities *[]string `json:"interfacePriorities"`
	}](r)
	if err != nil {
		utils.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	if request.InterfacePriorities == nil {
		utils.WriteError(w, http.StatusBadRequest, "interfacePriorities must be an array")
		return
	}
	settings := models.Settings{InterfacePriorities: *request.InterfacePriorities}
	if err := models.ValidateInterfacePriorities(settings.InterfacePriorities); err != nil {
		utils.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	a := h.app
	if err := a.UpdateSettings(settings); err != nil {
		utils.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	utils.WriteJson(w, http.StatusOK, a.Settings())
}
