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

func main() {
	// Настройка zerolog: ConsoleWriter только для интерактивного TTY.
	log.Logger = log.Output(newLogWriter(os.Stdout))
	log.Info().
		Str("version", constant.Version).
		Msg("starting MagiTrickle daemon")

	// Register signal handling before acquiring PID/resources so a SIGTERM during startup shuts down cleanly.
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)

	configureGC()

	pidFile, err := acquirePIDFile(constant.PIDPath)
	if err != nil {
		var running *alreadyRunningError
		if errors.As(err, &running) {
			log.Fatal().Msg(running.Error())
		}
		log.Fatal().Err(err).Msg("failed to create PID file")
	}
	defer pidFile.release()

	app, err := magitrickle.New()
	if err != nil {
		log.Error().Err(err).Msg("refusing to start")
		pidFile.release()
		os.Exit(1)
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
				// os.Exit skips the deferred cleanup. Init scripts and monitoring must see the failure.
				pidFile.release()
				os.Exit(1)
			}
			return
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
