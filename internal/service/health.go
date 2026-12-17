package service

import (
	"fmt"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/infra"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
)

type Health struct {
	redisClient  *infra.Redis
	postDataBase *infra.MomentsClient
}

func NewHealth(redis *infra.Redis, db *infra.MomentsClient) *Health {
	return &Health{redisClient: redis, postDataBase: db}
}

func (s *Health) HealthCheck(ctx *apicontext.ApiContext) (string, error) {
	ctx.Trace()

	var dbStatus, redisStatus string

	// Check the database connection. A failure is logged once with the cause by response.Error.
	if err := infra.CheckDatabaseConnection(s.postDataBase); err != nil {
		dbStatus = "Database connection failed: " + err.Error()
		return dbStatus, xerror.Wrap(xerror.ErrHealthCheckDbFailure, fmt.Errorf("health check: %w", err))
	} else {
		dbStatus = "Database is connected"
	}

	// Check the Redis connection
	if err := s.redisClient.CheckRedisConnection(); err != nil {
		redisStatus = "Redis connection failed: " + err.Error()
		return redisStatus, xerror.Wrap(xerror.ErrHealthCheckRedisFailure, fmt.Errorf("health check: redis: %w", err))
	} else {
		redisStatus = "Redis is connected"
	}

	checkResult := fmt.Sprintf("Database Status: %s, Redis Status: %s", dbStatus, redisStatus)

	return checkResult, nil
}
