package constant

// HTTPTimeouts is the HTTP-related timeout configuration
type HTTPTimeouts struct {
	RequestTimeout  int // request timeout (seconds)
	CacheMaxAge     int // maximum cache age (hours)
	ShutdownTimeout int // service shutdown timeout (seconds)
}

// DefaultHTTPTimeouts is the default HTTP timeout configuration
var DefaultHTTPTimeouts = HTTPTimeouts{
	RequestTimeout:  30,
	CacheMaxAge:     12,
	ShutdownTimeout: 5,
}

// ValidationConfig is the validation-related configuration
type ValidationConfig struct {
	EventIDLength      int   // event ID length
	PubkeyLength       int   // public key length
	SignatureLength    int   // signature length
	MaxContentLength   int   // maximum content length
	MaxMediaItems      int   // maximum number of media items
	MaxFutureTimeDiff  int   // maximum time difference into the future (seconds)
	MaxPastTimeDiff    int   // maximum time difference into the past (seconds)
	ValidScopeDaysList []int // list of valid scope days
}

// DefaultValidationConfig is the default validation configuration
var DefaultValidationConfig = ValidationConfig{
	EventIDLength:      64,
	PubkeyLength:       64,
	SignatureLength:    128,
	MaxContentLength:   5000,
	MaxMediaItems:      9,
	MaxFutureTimeDiff:  300,     // 5 minutes
	MaxPastTimeDiff:    2592000, // 30 days
	ValidScopeDaysList: []int{0, 3, 30, 180},
}

// GetHTTPTimeouts gets the HTTP timeout configuration
func GetHTTPTimeouts() HTTPTimeouts {
	return DefaultHTTPTimeouts
}

// GetValidationConfig gets the validation configuration
func GetValidationConfig() ValidationConfig {
	return DefaultValidationConfig
}
