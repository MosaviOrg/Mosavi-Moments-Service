package apicontext

import (
	"context"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/gin-contrib/requestid"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type ApiContext struct {
	context.Context
	TraceId       string
	ParentTraceId string
}

func (a *ApiContext) GetTraceID() string {
	if a == nil {
		return ""
	}
	return a.TraceId
}

func (a *ApiContext) GetParentTraceID() string {
	if a == nil {
		return ""
	}
	return a.ParentTraceId
}

func NewApiContext(c *gin.Context) *ApiContext {
	traceID := requestid.Get(c)
	if traceID == "" {
		traceID = c.GetHeader("X-Request-ID")
	}
	return &ApiContext{
		Context: context.Background(),
		TraceId: traceID,
	}
}

func New() *ApiContext {
	traceId, err := uuid.NewUUID()
	if err != nil {
		log.Warnf("generate trace id failed, using the zero id: %v", err)
	}
	return &ApiContext{
		Context: context.Background(),
		TraceId: traceId.String(),
	}
}

func (a *ApiContext) Trace() *ApiContext {
	traceId, err := uuid.NewUUID()
	if err != nil {
		log.Warnf("generate trace id failed, using the zero id: %v", err)
	}
	return &ApiContext{
		TraceId:       traceId.String(),
		ParentTraceId: a.TraceId,
	}
}
