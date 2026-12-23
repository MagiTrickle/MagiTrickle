package api

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"

	v1 "magitrickle/api/v1"
	"magitrickle/app"
	"magitrickle/constant"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/rs/zerolog/log"
)

func SetupUnixSocket(ctx context.Context, a app.Main, errChan chan error) (*http.Server, error) {
	if err := os.Remove(constant.SockPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("failed to remove existing UNIX socket: %w", err)
	}

	socket, err := net.Listen("unix", constant.SockPath)
	if err != nil {
		return nil, fmt.Errorf("error while serving UNIX socket: %v", err)
	}

	r := chi.NewRouter()
	r.Use(middleware.Recoverer)
	r.Mount("/api/v1", v1.NewRouter(a))

	srv := &http.Server{
		Handler:     r,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}

	log.Info().Msgf("Starting UNIX socket on %s", constant.SockPath)
	go func() {
		if e := srv.Serve(socket); e != nil && e != http.ErrServerClosed {
			errChan <- fmt.Errorf("failed to serve UNIX socket: %v", e)
		}
		socket.Close()
		os.Remove(constant.SockPath)
	}()

	return srv, nil
}
