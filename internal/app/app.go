package app

import (
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/controller"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/cron"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/infra"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/repo"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/server"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/service"
	"go.uber.org/fx"
)

func NewServer(additionalOpts ...fx.Option) *fx.App {
	envConfig, err := config.LoadEnv()
	if err != nil {
		log.Fatalf("load configuration: %v", err)
	}
	if _, err := log.Setup(envConfig.Basic.Env, envConfig.Basic.LogLevel); err != nil {
		log.Warnf("configuration: %v", err)
	}
	baseOpts := []fx.Option{
		fx.WithLogger(log.FxLogger), // fx events at DEBUG (failures ERROR) through the service logger
		fx.Supply(envConfig),
		infra.Module(),
		controller.Module(),
		repo.Module(),
		service.Module(),
		server.Module(),
		cron.Module(),
	}

	return fx.New(append(baseOpts, additionalOpts...)...)
}
