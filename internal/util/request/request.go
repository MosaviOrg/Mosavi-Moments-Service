package request

import (
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"reflect"
	"regexp"
	"strings"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/gin-gonic/gin"
	"github.com/go-playground/validator/v10"
)

func QueryParser[R any](c *gin.Context) (req R, err error) {
	if err = c.BindQuery(&req); err != nil {
		return req, xerror.ErrRequestParamsFormatError
	}
	if err = validator.New().Struct(&req); err != nil {
		return req, xerror.ErrRequestParamsValidateError
	}
	return
}

func PathParamsParser[R any](c *gin.Context) (req R, err error) {
	for i := range reflect.TypeOf(req).NumField() {
		fieldName := reflect.TypeOf(req).Field(i).Tag.Get("param")
		fieldValue := c.Param(fieldName)
		reflect.ValueOf(&req).Elem().Field(i).SetString(fieldValue)
	}

	if err = validator.New().Struct(req); err != nil {
		return req, xerror.ErrRequestParamsValidateError
	}

	return req, nil
}

func MultipartFormParse[R any](c *gin.Context, jsonDataField string, fileField string) (req R, file *multipart.FileHeader, err error) {
	jsonData := c.PostForm(jsonDataField) // get the JSON string data
	if jsonData == "" {
		return req, nil, xerror.ErrMultipartFormReqJsonDataError // parse the JSON string into req
	}
	err = json.Unmarshal([]byte(jsonData), &req)
	if err != nil {
		return req, nil, xerror.ErrMultipartFormReqJsonParseError
	}
	file, err = c.FormFile(fileField) // get the file
	if err != nil {
		return req, nil, xerror.ErrMultipartFormReqFileError
	}

	return req, file, nil
}

func MultipartFormFieldParse[R any](c *gin.Context) (req R, err error) {
	if err := c.ShouldBind(&req); err != nil {
		var unmarshalTypeError *json.UnmarshalTypeError
		var validationErrs validator.ValidationErrors

		if errors.As(err, &unmarshalTypeError) {
			detailedError := xerror.New(
				fmt.Sprintf("JSON unmarshal error: expected type for '%s' is '%s', but received value of type '%s'",
					unmarshalTypeError.Field, unmarshalTypeError.Type, unmarshalTypeError.Value),
				xerror.ErrRequestParamsValidateError.Code)
			return req, detailedError
		}

		if errors.As(err, &validationErrs) {
			var errMegs []string
			for _, vErr := range validationErrs {
				errMsg := fmt.Sprintf("Field error for '%s': %s", vErr.Field(), vErr.ActualTag())
				errMegs = append(errMegs, errMsg)
			}
			fullErrMsg := strings.Join(errMegs, ", ")
			validationError := xerror.New(fullErrMsg, xerror.ErrRequestParamsValidateError.Code)
			return req, validationError
		}

		return req, xerror.ErrRequestParamsValidateError
	}
	return req, nil
}

var (
	uaVersionFormat  = regexp.MustCompile(`(?i)\bversion/[0-9]+(?:\.[0-9]+){0,3}\b`)
	uaLanguageFormat = regexp.MustCompile(`(?:^|\s)Language/\S+`)
)

// CheckUserAgentFormat checks that ua has the format of the apps' User-Agent: a numeric "Version/<n>[.<n>...]" token and
// a "Language/<code>" token (e.g. "Version/2.0.0 Build/1 OS/ios Language/en"). Only the format is checked: the values
// are not returned and never change how a request is handled, so every client is served the same way.
func CheckUserAgentFormat(ua string) error {
	if !uaVersionFormat.MatchString(ua) {
		return errors.New("version not found in UA")
	}

	if !uaLanguageFormat.MatchString(ua) {
		return errors.New("language not found in UA")
	}

	return nil
}
