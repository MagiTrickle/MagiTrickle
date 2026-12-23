//go:build !entware_kn

package v1

import "github.com/go-chi/chi/v5"

func (h *Handler) registerKeeneticRoutes(chi.Router) {}
