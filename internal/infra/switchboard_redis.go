package infra

import (
	"crypto/tls"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	redisv9 "github.com/redis/go-redis/v9"
)

type SwitchboardRedis struct {
	// Stream is the client of Redis.SwitchboardDB: go-common svcstream reads the messages Switchboard sends to this service
	// from it, and go-common pushstream writes the ws-gateway shard stream to it (requires go-redis v9).
	Stream *redisv9.Client
}

func NewSwitchboardRedis(cfg config.Env) *SwitchboardRedis {
	envRedis := cfg.Redis

	options := &redisv9.Options{
		Addr:     envRedis.Host + ":" + envRedis.Port,
		Password: envRedis.Password,
		DB:       envRedis.SwitchboardDB,
	}

	if envRedis.TLS {
		options.TLSConfig = &tls.Config{
			MinVersion: tls.VersionTLS12,
		}
	}

	return &SwitchboardRedis{Stream: redisv9.NewClient(options)}
}
