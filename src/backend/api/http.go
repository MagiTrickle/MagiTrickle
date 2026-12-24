package api

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"magitrickle/api/auth"
	"magitrickle/api/utils"
	v1 "magitrickle/api/v1"
	"magitrickle/app"
	"magitrickle/constant"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/rs/zerolog/log"
)

const (
	noSkinFoundPlaceholder = "<!DOCTYPE html><html><head><title>MagiTrickle</title></head><body><h1>MagiTrickle</h1><p>Please install MagiTrickle skin before using WebUI!</p></body></html>"
	skinsFolderLocation    = constant.AppShareDir + "/skins"
)

func init() {
	_ = mime.AddExtensionType(".woff2", "font/woff2")
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
}

func SetupHTTP(ctx context.Context, a app.Main, errChan chan error) (*http.Server, error) {
	if !a.Config().HTTPWeb.Enabled {
		log.Info().Msg("HTTP WebUI disabled by configuration")
		return nil, nil
	}

	addr := fmt.Sprintf("%s:%d", a.Config().HTTPWeb.Host.Address, a.Config().HTTPWeb.Host.Port)
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("error while listening HTTP %s: %v", addr, err)
	}

	// Создаем основной роутер и монтируем API-роутер, а также статику
	r := chi.NewRouter()
	r.Use(middleware.Recoverer)
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.URL.Path, "/api/") {
				next.ServeHTTP(w, r)
				return
			}
			if !a.Config().HTTPWeb.Auth.Enabled || r.URL.Path == "/api/v1/auth" {
				next.ServeHTTP(w, r)
				return
			}
			auth.Middleware(a)(next).ServeHTTP(w, r)
		})
	})
	r.Mount("/api/v1", v1.NewRouter(a))
	skinHandler := func(w http.ResponseWriter, r *http.Request) {
		serveSkin(skinsFolderLocation, a.Config().HTTPWeb.Skin, w, r)
	}
	r.Get("/*", skinHandler)
	r.Head("/*", skinHandler)

	srv := &http.Server{
		Handler:     r,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}

	log.Info().Msgf("Starting HTTP server on %s", addr)
	go func() {
		if e := srv.Serve(listener); e != nil && e != http.ErrServerClosed {
			errChan <- fmt.Errorf("failed to serve HTTP: %v", e)
		}
		listener.Close()
	}()
	return srv, nil
}

func serveSkin(skinsDir, skin string, w http.ResponseWriter, r *http.Request) {
	reqPath := path.Clean("/" + r.URL.Path)
	if skin == "" || skin == "." || skin == ".." || strings.ContainsAny(skin, `/\`+"\x00") || strings.ContainsRune(reqPath, '\x00') {
		serveSkinNotFound(w, r, reqPath)
		return
	}

	skinDir := http.Dir(filepath.Join(skinsDir, skin))
	f, stat, err := openSkinFile(skinDir, reqPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			serveSkinNotFound(w, r, reqPath)
			return
		}
		log.Error().Err(err).Str("path", reqPath).Msg("failed to serve skin file")
		utils.WriteError(w, http.StatusInternalServerError, "failed to read file")
		return
	}
	defer f.Close()

	if stat.IsDir() {
		serveSkinNotFound(w, r, reqPath)
		return
	}
	if stat.Name() == "index.html" {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, stat.Name(), stat.ModTime(), f)
}

func openSkinFile(skinDir http.Dir, reqPath string) (http.File, os.FileInfo, error) {
	f, err := skinDir.Open(reqPath)
	if err != nil {
		return nil, nil, err
	}
	stat, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !stat.IsDir() {
		return f, stat, nil
	}
	f.Close()

	f, err = skinDir.Open(path.Join(reqPath, "index.html"))
	if err != nil {
		return nil, nil, err
	}
	stat, err = f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, stat, nil
}

func serveSkinNotFound(w http.ResponseWriter, r *http.Request, reqPath string) {
	if reqPath == "/" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		if r.Method != http.MethodHead {
			w.Write([]byte(noSkinFoundPlaceholder))
		}
		return
	}
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		return
	}
	utils.WriteError(w, http.StatusNotFound, "file not found")
}
