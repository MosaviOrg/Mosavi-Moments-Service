package response

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/res"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/logmask"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/encrypt"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// CodeKey is the gin context key of the app code of the answer (0 = success), read by the access log: every answer
// is sent with HTTP 200, so the app code is what tells a failed request from a successful one.
const CodeKey = "app_code"

// maxLoggedClientError bounds the error text of a refused request in the log; it can quote client input.
const maxLoggedClientError = 256

// Success  response
func Success[T any](c *gin.Context, data T, code int, msg string) {
	r := res.Result[T]{}

	r.Data = data
	r.Msg = msg
	r.Code = code

	c.Set(CodeKey, code)
	c.JSON(http.StatusOK, r)
}

// EncryptSuccess  response
func EncryptSuccess[T any](c *gin.Context, data T, code int, msg, pubkey string, config config.Env, isRespEncrypt bool) {
	r := res.Result[T]{}

	r.Data = data
	r.Msg = msg
	r.Code = code

	if !isRespEncrypt {
		c.Header("x-content-ek", "")
		c.Set(CodeKey, code)
		c.JSON(http.StatusOK, r)
		return
	}

	resultJSON, err := json.Marshal(r)
	if err != nil {
		logEncryptFailure(c, "marshal response", pubkey, err)
		write(c, xerror.ErrInteractionsInvalidRequestFormat)
		return
	}
	encryptedResult, err := encrypt.HybridEncryptAES(resultJSON, pubkey, config)
	if err != nil {
		logEncryptFailure(c, "encrypt response", pubkey, err)
		write(c, xerror.ErrInteractionsInvalidRequestFormat)
		return
	}
	log.Debugf("response encrypted: plain_bytes=%d, cipher_bytes=%d", len(resultJSON), len(encryptedResult.Body.CT))

	c.Header("x-content-ek", encryptedResult.Header.EK)
	c.Set(CodeKey, code)
	c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(encryptedResult.Body.CT))
}

// logEncryptFailure logs a response that could not be built after the request itself succeeded: a server fault,
// although the client is answered with the code of an invalid request (unchanged wire behaviour).
func logEncryptFailure(c *gin.Context, step, pubkey string, err error) {
	log.Logger().Error(step+" failed",
		zap.String("route", route(c)),
		zap.String("pubkey", logmask.Pubkey(pubkey)),
		zap.Int("code", xerror.ErrInteractionsInvalidRequestFormat.Code),
		zap.String("error", logmask.Error(err)),
	)
}

// Error answers a failed request and writes the one log line of the failure, with the level picked from the class
// of the app code (LevelFor): ERROR with the cause for a server fault, DEBUG for a refused request. Lower layers
// return the error instead of logging it; xerror.Wrap keeps the cause of a server fault for this line.
func Error(c *gin.Context, err error) {
	code := write(c, err)
	logFailure(c, code, err)
}

// write sends the error answer and returns its app code.
func write(c *gin.Context, err error) int {
	r := res.Result[any]{}
	var (
		e *xerror.Error
	)
	if errors.As(err, &e) {
		r.Msg = e.Msg
		r.Code = e.Code
	} else {
		r.Msg = xerror.ErrInternalServerError.Msg
		r.Code = xerror.ErrInternalServerError.Code
	}
	r.Data = map[string]any{}
	c.Set(CodeKey, r.Code)
	c.JSON(http.StatusOK, r)
	return r.Code
}

// LevelFor returns the log level of a failed request answered with code: ERROR for a server fault, DEBUG for a
// request refused because of the client (validation, not found, permission, limits).
func LevelFor(code int) zapcore.Level {
	if xerror.IsServerFault(code) {
		return zapcore.ErrorLevel
	}
	return zapcore.DebugLevel
}

func logFailure(c *gin.Context, code int, err error) {
	level := LevelFor(code)
	if !log.Enabled(level) {
		return
	}
	text := logmask.Error(err)
	msg := "request failed"
	if level < zapcore.ErrorLevel {
		msg = "request refused"
		if len(text) > maxLoggedClientError {
			text = text[:maxLoggedClientError] + "..."
		}
	}
	log.Logger().Check(level, msg).Write(
		zap.Int("code", code),
		zap.String("route", route(c)),
		zap.String("pubkey", logmask.Pubkey(c.GetHeader("pubkey"))),
		zap.String("error", text),
	)
}

// route returns the method and the route pattern of the request (ids are not part of the pattern).
func route(c *gin.Context) string {
	if c.Request == nil {
		return ""
	}
	path := c.FullPath()
	if path == "" {
		path = "unmatched"
	}
	return c.Request.Method + " " + path
}
