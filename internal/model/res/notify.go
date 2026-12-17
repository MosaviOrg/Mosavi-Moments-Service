package res

// OnlineTriggerData is the response data of a successful online status report
type OnlineTriggerData struct {
	// Per the OpenAPI specification, an empty object means success, with no extra fields
}

// OnlineTriggerResponse is the response of a successful online status report
// Uses the ReportFriendRelationsSuccess structure of the OpenAPI document
type OnlineTriggerResponse struct {
	Code int32              `json:"code"` // business status code, 0 means success
	Msg  string             `json:"msg"`  // business message
	Data *OnlineTriggerData `json:"data"` // response data (empty object)
}

// NewOnlineTriggerSuccessResponse creates a success response
func NewOnlineTriggerSuccessResponse() *OnlineTriggerResponse {
	return &OnlineTriggerResponse{
		Code: 0,
		Msg:  "ok",
		Data: &OnlineTriggerData{},
	}
}
