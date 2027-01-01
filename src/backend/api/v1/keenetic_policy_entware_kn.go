//go:build entware_kn

package v1

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"magitrickle/api/utils"
	"magitrickle/api/v1/types"
	"magitrickle/app"
	"magitrickle/models"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog/log"
)

const (
	keeneticPolicyReqLimit = 4096
	keeneticTokenReqLimit  = 8192
)

func (h *Handler) registerKeeneticRoutes(r chi.Router) {
	r.Route("/keenetic", func(r chi.Router) {
		r.Get("/policies", h.GetKeeneticPolicies)
		r.Get("/clients", h.GetKeeneticClients)
		r.Get("/policy", h.GetKeeneticPolicy)
		r.Put("/policy", h.PutKeeneticPolicy)
		r.Get("/token", h.GetKeeneticToken)
		r.Put("/token", h.PutKeeneticToken)
		r.Delete("/token", h.DeleteKeeneticToken)
	})
}

func (h *Handler) keeneticController() (app.KeeneticPolicyController, bool) {
	ctrl, ok := h.app.(app.KeeneticPolicyController)
	return ctrl, ok
}

func respFromKeeneticStatus(s models.KeeneticPolicyStatus) types.KeeneticPolicyStatusRes {
	return types.KeeneticPolicyStatusRes{
		Settings: types.KeeneticPolicySettings{
			Enabled:  s.Settings.Enabled,
			PolicyID: s.Settings.PolicyID,
			Mode:     s.Settings.Mode,
		},
		Runtime: types.KeeneticPolicyRuntime{
			State:  s.Runtime.State,
			Reason: s.Runtime.Reason,
		},
	}
}

// GetKeeneticPolicies
//
//	@Summary		Получить список политик Keenetic
//	@Description	Возвращает список политик маршрутизации Keenetic из локального RCI
//	@Tags			keenetic
//	@Produce		json
//	@Success		200	{object}	types.KeeneticPoliciesRes
//	@Failure		502	{object}	types.KeeneticPolicyErrorRes
//	@Router			/api/v1/keenetic/policies [get]
func (h *Handler) GetKeeneticPolicies(w http.ResponseWriter, r *http.Request) {
	ctrl, ok := h.keeneticController()
	if !ok {
		utils.WriteError(w, http.StatusNotFound, "keenetic policy is not supported")
		return
	}
	policies, err := ctrl.ListKeeneticPolicies(r.Context())
	if err != nil {
		log.Debug().Err(err).Msg("failed to list keenetic policies")
		utils.WriteJson(w, http.StatusBadGateway, types.KeeneticPolicyErrorRes{
			Code:  "KEENETIC_RCI_UNAVAILABLE",
			Error: "Cannot read Keenetic policies through the local RCI API",
		})
		return
	}

	items := make([]types.KeeneticPolicyItem, len(policies))
	for i, p := range policies {
		items[i] = types.KeeneticPolicyItem{
			ID:        p.ID,
			Name:      p.Name,
			Available: p.Available,
		}
	}
	utils.WriteJson(w, http.StatusOK, types.KeeneticPoliciesRes{Policies: items})
}

// GetKeeneticClients
//
//	@Summary		Получить имена клиентов Keenetic
//	@Description	Возвращает отображение IP -> имя клиента из локального RCI
//	@Tags			keenetic
//	@Produce		json
//	@Success		200	{object}	types.KeeneticClientsRes
//	@Failure		502	{object}	types.KeeneticPolicyErrorRes
//	@Router			/api/v1/keenetic/clients [get]
func (h *Handler) GetKeeneticClients(w http.ResponseWriter, r *http.Request) {
	ctrl, ok := h.keeneticController()
	if !ok {
		utils.WriteError(w, http.StatusNotFound, "keenetic clients are not supported")
		return
	}
	clients, err := ctrl.ListKeeneticClients(r.Context())
	if err != nil {
		log.Debug().Err(err).Msg("failed to list keenetic clients")
		utils.WriteJson(w, http.StatusBadGateway, types.KeeneticPolicyErrorRes{
			Code:  "KEENETIC_RCI_UNAVAILABLE",
			Error: "Cannot read Keenetic clients through the local RCI API",
		})
		return
	}
	if clients == nil {
		clients = map[string]string{}
	}
	utils.WriteJson(w, http.StatusOK, types.KeeneticClientsRes{Clients: clients})
}

// GetKeeneticPolicy
//
//	@Summary		Получить настройки фильтра по политике Keenetic
//	@Description	Возвращает текущие настройки и runtime-статус фильтра политики Keenetic
//	@Tags			keenetic
//	@Produce		json
//	@Success		200	{object}	types.KeeneticPolicyStatusRes
//	@Router			/api/v1/keenetic/policy [get]
func (h *Handler) GetKeeneticPolicy(w http.ResponseWriter, r *http.Request) {
	ctrl, ok := h.keeneticController()
	if !ok {
		utils.WriteError(w, http.StatusNotFound, "keenetic policy is not supported")
		return
	}
	utils.WriteJson(w, http.StatusOK, respFromKeeneticStatus(ctrl.KeeneticPolicyStatus()))
}

// PutKeeneticPolicy
//
//	@Summary		Обновить настройки фильтра по политике Keenetic
//	@Description	Обновляет настройки фильтра политики Keenetic, применяет их к netfilter и сохраняет конфиг
//	@Tags			keenetic
//	@Accept			json
//	@Produce		json
//	@Param			json	body		types.KeeneticPolicyReq	true	"Настройки политики"
//	@Success		200		{object}	types.KeeneticPolicyStatusRes
//	@Failure		400		{object}	types.ErrorRes
//	@Failure		500		{object}	types.KeeneticPolicyApplyErrorRes
//	@Failure		502		{object}	types.KeeneticPolicyErrorRes
//	@Router			/api/v1/keenetic/policy [put]
func (h *Handler) PutKeeneticPolicy(w http.ResponseWriter, r *http.Request) {
	ctrl, ok := h.keeneticController()
	if !ok {
		utils.WriteError(w, http.StatusNotFound, "keenetic policy is not supported")
		return
	}

	dec := json.NewDecoder(io.LimitReader(r.Body, keeneticPolicyReqLimit+1))
	dec.DisallowUnknownFields()
	var req types.KeeneticPolicyReq
	if err := dec.Decode(&req); err != nil {
		utils.WriteError(w, http.StatusBadRequest, "Expected enabled (boolean), policy_id (string) and mode (include or exclude)")
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		utils.WriteError(w, http.StatusBadRequest, "Expected a single JSON object")
		return
	}
	if req.Enabled == nil || req.PolicyID == nil || req.Mode == nil ||
		(*req.Mode != models.KeeneticPolicyModeInclude && *req.Mode != models.KeeneticPolicyModeExclude) {
		utils.WriteError(w, http.StatusBadRequest, "Expected enabled (boolean), policy_id (string) and mode (include or exclude)")
		return
	}

	desired := models.AppConfigKeeneticPolicy{
		Enabled:  *req.Enabled,
		PolicyID: *req.PolicyID,
		Mode:     *req.Mode,
	}
	status, err := ctrl.SetKeeneticPolicy(r.Context(), desired)
	if err != nil {
		var applyErr *app.KeeneticPolicyApplyError
		switch {
		case errors.Is(err, app.ErrKeeneticPolicyInvalid):
			utils.WriteError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, app.ErrKeeneticRCIUnavailable):
			utils.WriteJson(w, http.StatusBadGateway, types.KeeneticPolicyErrorRes{
				Code:  "KEENETIC_RCI_UNAVAILABLE",
				Error: "Cannot read Keenetic policies through the local RCI API",
			})
		case errors.As(err, &applyErr):
			res := respFromKeeneticStatus(applyErr.Status)
			msg := "Failed to apply netfilter rules; check the system log and retry or disable the policy filter."
			if applyErr.Code == app.KeeneticPolicyErrCodePersistence {
				msg = "Failed to save configuration; settings are active only in memory. Retry saving."
			}
			utils.WriteJson(w, http.StatusInternalServerError, types.KeeneticPolicyApplyErrorRes{
				Code:     applyErr.Code,
				Applied:  true,
				Error:    msg,
				Settings: res.Settings,
				Runtime:  res.Runtime,
			})
		default:
			utils.WriteError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}

	utils.WriteJson(w, http.StatusOK, respFromKeeneticStatus(status))
}

// GetKeeneticToken
//
//	@Summary		Статус RCI-токена Keenetic
//	@Description	Возвращает, задан ли RCI-токен для запросов к локальному RCI API Keenetic
//	@Tags			keenetic
//	@Produce		json
//	@Success		200	{object}	types.KeeneticRCITokenRes
//	@Router			/api/v1/keenetic/token [get]
func (h *Handler) GetKeeneticToken(w http.ResponseWriter, r *http.Request) {
	ctrl, ok := h.keeneticController()
	if !ok {
		utils.WriteError(w, http.StatusNotFound, "keenetic RCI token is not supported")
		return
	}
	utils.WriteJson(w, http.StatusOK, types.KeeneticRCITokenRes{Configured: ctrl.HasKeeneticRCIToken()})
}

// PutKeeneticToken
//
//	@Summary		Сохранить RCI-токен Keenetic
//	@Description	Сохраняет или очищает (при пустой строке) RCI-токен для локального RCI API Keenetic
//	@Tags			keenetic
//	@Accept			json
//	@Produce		json
//	@Param			json	body		types.KeeneticRCITokenReq	true	"RCI токен"
//	@Success		200		{object}	types.KeeneticRCITokenRes
//	@Failure		400		{object}	types.ErrorRes
//	@Failure		500		{object}	types.ErrorRes
//	@Router			/api/v1/keenetic/token [put]
func (h *Handler) PutKeeneticToken(w http.ResponseWriter, r *http.Request) {
	ctrl, ok := h.keeneticController()
	if !ok {
		utils.WriteError(w, http.StatusNotFound, "keenetic RCI token is not supported")
		return
	}

	dec := json.NewDecoder(io.LimitReader(r.Body, keeneticTokenReqLimit+1))
	dec.DisallowUnknownFields()
	var req types.KeeneticRCITokenReq
	if err := dec.Decode(&req); err != nil || req.Token == nil {
		utils.WriteError(w, http.StatusBadRequest, "Expected token (string)")
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		utils.WriteError(w, http.StatusBadRequest, "Expected a single JSON object")
		return
	}

	if *req.Token == "" {
		if err := ctrl.DeleteKeeneticRCIToken(); err != nil {
			utils.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		utils.WriteJson(w, http.StatusOK, types.KeeneticRCITokenRes{Configured: false})
		return
	}

	if err := ctrl.SetKeeneticRCIToken(*req.Token); err != nil {
		if errors.Is(err, app.ErrKeeneticRCITokenInvalid) {
			utils.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		utils.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	utils.WriteJson(w, http.StatusOK, types.KeeneticRCITokenRes{Configured: true})
}

// DeleteKeeneticToken
//
//	@Summary		Удалить RCI-токен Keenetic
//	@Description	Удаляет сохранённый RCI-токен Keenetic
//	@Tags			keenetic
//	@Produce		json
//	@Success		200	{object}	types.KeeneticRCITokenRes
//	@Failure		500	{object}	types.ErrorRes
//	@Router			/api/v1/keenetic/token [delete]
func (h *Handler) DeleteKeeneticToken(w http.ResponseWriter, r *http.Request) {
	ctrl, ok := h.keeneticController()
	if !ok {
		utils.WriteError(w, http.StatusNotFound, "keenetic RCI token is not supported")
		return
	}
	if err := ctrl.DeleteKeeneticRCIToken(); err != nil {
		utils.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	utils.WriteJson(w, http.StatusOK, types.KeeneticRCITokenRes{Configured: false})
}
