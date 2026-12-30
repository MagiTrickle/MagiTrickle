package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"magitrickle"
	"magitrickle/constant"

	"github.com/rs/zerolog/log"
)

type daemonApp interface {
	Start(context.Context) error
	LoadConfig() error
}

func main() {
	// Настройка zerolog: ConsoleWriter только для интерактивного TTY.
	log.Logger = log.Output(newLogWriter(os.Stdout))

	// Register signal handling before acquiring PID/resources so a SIGTERM during startup shuts down cleanly.
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)

	code := run(sigChan, constant.PIDPath, func() (daemonApp, error) {
		return magitrickle.New()
	})
	if code != 0 {
		os.Exit(code)
	}
}

func run(sigChan <-chan os.Signal, pidPath string, newApp func() (daemonApp, error)) int {
	log.Info().
		Str("version", constant.Version).
		Msg("starting MagiTrickle daemon")

	configureGC()

	pidFile, err := acquirePIDFile(pidPath)
	if err != nil {
		var running *alreadyRunningError
		if errors.As(err, &running) {
			log.Error().Msg(running.Error())
		} else {
			log.Error().Err(err).Msg("failed to create PID file")
		}
		return 1
	}
	defer pidFile.release()

	app, err := newApp()
	if err != nil {
		log.Error().Err(err).Msg("refusing to start")
		return 1
	}

	log.Info().Msg("starting service")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Запуск ядра приложения в горутине
	appResult := make(chan error, 1)
	go func() {
		appResult <- app.Start(ctx)
	}()

	var once sync.Once
	shutdown := func() {
		log.Info().Msg("shutting down service")
		cancel()
	}

	for {
		select {
		case err := <-appResult:
			if err != nil {
				log.Error().Err(err).Msg("failed to start application")
			}
			once.Do(shutdown)
			log.Info().Msg("service stopped")
			if err != nil {
				return 1
			}
			return 0
		case sig := <-sigChan:
			log.Info().Msgf("received signal: %v", sig)
			switch sig {
			case os.Interrupt, syscall.SIGTERM:
				once.Do(shutdown)
			case syscall.SIGHUP:
				if err := app.LoadConfig(); err != nil {
					log.Error().Err(err).Msg("failed to reload config")
				}
			}
		}
	}
}
