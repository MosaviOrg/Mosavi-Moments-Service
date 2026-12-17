package constant

// QueryLimits is the database query limit configuration
type QueryLimits struct {
	// Table query limits
	MaxTablesForPosts        int // maximum number of tables for post queries
	MaxTablesForInteractions int // maximum number of tables for interaction queries
	MaxTablesForDetail       int // maximum number of tables for detail queries

	// Result count limits
	MaxInteractionsPerTable int // interaction query limit per table
	MaxInteractionsTotal    int // total interaction limit
	MaxLikesDisplay         int // limit of displayed likes
	MaxRepliesDisplay       int // limit of displayed replies

	// Pagination limits
	DefaultPageLimit int // default page size
	MaxPageLimit     int // maximum page size

	// Time-related
	MaxQueryPeriods      int   // maximum number of query periods
	MaxQueryDays         int   // maximum number of query days
	InteractionStaleDays int64 // interaction staleness (milliseconds)
}

// DefaultQueryLimits is the default query limit configuration
var DefaultQueryLimits = QueryLimits{
	// Table query limits
	MaxTablesForPosts:        20,
	MaxTablesForInteractions: 10,
	MaxTablesForDetail:       12,

	// Result count limits
	MaxInteractionsPerTable: 100,
	MaxInteractionsTotal:    100,
	MaxLikesDisplay:         100,
	MaxRepliesDisplay:       100,

	// Pagination limits
	DefaultPageLimit: 100,
	MaxPageLimit:     200,

	// Time-related
	MaxQueryPeriods:      10,
	MaxQueryDays:         1095, // 3 years = 3*365 days
	InteractionStaleDays: 3000, // interactions within 3 seconds are considered fresh
}

// GetQueryLimits gets the query limit configuration
func GetQueryLimits() QueryLimits {
	// This can later be extended to read from a configuration file or environment variables
	return DefaultQueryLimits
}
