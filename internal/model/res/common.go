package res

type Result[T any] struct {
	// Code response code
	Code int `json:"code" validate:"required"`
	// Msg response msg
	Msg string `json:"msg" validate:"required"`
	// Data response payload
	Data T `json:"data"`
}

type ListResult[T any] struct {
	Result[T]
	Size int `json:"size"`
}

type ResultSuccess struct {
	// Code response code
	Code int `json:"code"`
	// Msg response msg
	Msg string `json:"msg"`
	// Data response payload
	Data string `json:"data"`
}
