package infra

import (
	"crypto/tls"
	"fmt"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	"github.com/go-redis/redis"
)

type Redis struct {
	Client *redis.Client
}

func NewRedis(config config.Env) *Redis {
	envRedis := config.Redis

	// Create the Redis connection options
	options := &redis.Options{
		Addr:     envRedis.Host + ":" + envRedis.Port,
		Password: envRedis.Password,
		DB:       envRedis.MomentsDB,
	}

	// If the redis-tls flag is true, add the TLS configuration
	if envRedis.TLS {
		options.TLSConfig = &tls.Config{
			MinVersion: tls.VersionTLS12,
		}
	}

	client := redis.NewClient(options)

	return &Redis{Client: client}
}

// CheckRedisConnection checks the Redis connection
func (r *Redis) CheckRedisConnection() error {
	pong, err := r.Client.Ping().Result()
	if err != nil {
		return err
	}
	if pong != "PONG" {
		return fmt.Errorf("unexpected response from Redis: %s", pong)
	}
	return nil
}
