package auth

import (
	"net/http"

	"magitrickle/api/utils"
	"magitrickle/app"
)

type LoginRequest struct {
	Login    string `json:"login"`
	Password string `json:"password"`
}

type LoginResponse struct {
	Token string `json:"token"`
}

type StatusResponse struct {
	Enabled bool `json:"enabled"`
}

// StatusHandler
//
//	@Summary		Статус авторизации
//	@Description	Показывает, требуется ли вход
//	@Tags			auth
//	@Produce		json
//	@Success		200	{object}	auth.StatusResponse
//	@Router			/api/v1/auth [get]
func StatusHandler(app app.Main) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.WriteJson(w, http.StatusOK, StatusResponse{Enabled: app.Config().HTTPWeb.Auth.Enabled})
	}
}

// LoginHandler
//
//	@Summary		Вход
//	@Description	Проверяет логин и пароль Entware и возвращает токен для заголовка "Authorization: Bearer <токен>"
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Param			json	body		auth.LoginRequest	true	"Тело запроса"
//	@Success		200		{object}	auth.LoginResponse
//	@Failure		400		{object}	types.ErrorRes
//	@Failure		403		{object}	types.ErrorRes
//	@Failure		404		{object}	types.ErrorRes	"Авторизация выключена"
//	@Router			/api/v1/auth [post]
func LoginHandler(app app.Main) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !app.Config().HTTPWeb.Auth.Enabled {
			utils.WriteError(w, http.StatusNotFound, "Auth disabled")
			return
		}

		req, err := utils.ReadJson[LoginRequest](r)
		if err != nil {
			utils.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		if req.Login == "" || req.Password == "" {
			utils.WriteError(w, http.StatusBadRequest, "missing credentials")
			return
		}

		token, err := Authenticate(req.Login, req.Password)
		if err != nil {
			utils.WriteError(w, http.StatusForbidden, "Invalid credentials")
			return
		}
		utils.WriteJson(w, http.StatusOK, LoginResponse{Token: token})
	}
}
