package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/app"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/gin-gonic/gin"
	"go.uber.org/fx"
	"go.uber.org/zap"
)

func Run() {
	app.NewServer(fx.Invoke(run)).Run()
}

func run(lc fx.Lifecycle, app *gin.Engine, config config.Env) {
	srv := &http.Server{
		Addr:              config.Basic.HttpAddress,
		Handler:           app,
		ReadHeaderTimeout: 10 * time.Second, // Fix gosec G112: prevent Slowloris attacks
	}
	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			log.Logger().Info("server listening",
				zap.String("address", config.Basic.HttpAddress),
				zap.String("env", config.Basic.Env),
				zap.String("log_level", log.Logger().Level().String()),
				zap.String("post_view_mode", config.PostView.EffectiveMode()),
			)
			go func() {
				if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
					log.Fatalf("http server failed: %v", err)
				} else {
					log.Infof("http server closed")
				}
			}()
			return nil
		},
		OnStop: func(shutdownCtx context.Context) error {
			log.Infof("shutting down the http server")
			ctx, cancel := context.WithTimeout(shutdownCtx, 5*time.Second)
			defer cancel()
			if err := srv.Shutdown(ctx); err != nil {
				log.Errorf("graceful shutdown of the http server failed: %v", err)
				return err
			}
			log.Infof("http server shut down")
			if err := log.Shutdown(ctx); err != nil {
				log.Warnf("logger shutdown failed: %v", err)
			}
			return nil
		},
	})
}
