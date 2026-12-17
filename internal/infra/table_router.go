package infra

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"gorm.io/gorm"
)

// TableRouter is the table routing manager
type TableRouter struct {
	db             *gorm.DB
	mutex          sync.RWMutex
	tables         map[string]bool         // cache of created tables
	preCreateNext  map[string]bool         // marks of next-period tables already pre-created
	currentPeriod  string                  // period currently in use
	config         TableRouterConfig       // configuration options
	shardingConfig config.TableSharding    // sharding strategy configuration
	tableSchemas   map[string]*TableSchema // table schema definitions

	mu          sync.RWMutex
	existsCache map[string]bool
}

// TableSchema is a table schema definition
type TableSchema struct {
	BaseTable string
	Columns   []ColumnDef
	Indexes   []IndexDef
}

// ColumnDef is a column definition
type ColumnDef struct {
	Name        string
	Type        string
	Constraints string
}

// IndexDef is an index definition
type IndexDef struct {
	Name      string
	Columns   string
	Condition string // WHERE condition, optional
}

// TableRouterConfig is the table routing configuration
type TableRouterConfig struct {
	PreCreateNext      bool // whether to pre-create the next-period table
	PreCreateTrigger   int  // threshold that triggers pre-creation (how many days into the current period before the next period is pre-created)
	MaxPreCreatePeriod int  // maximum number of periods to pre-create
}

// NewTableRouter creates the table routing manager
func NewTableRouter(db *gorm.DB, envConfig config.Env) *TableRouter {
	tr := &TableRouter{
		db:             db,
		tables:         make(map[string]bool),
		preCreateNext:  make(map[string]bool),
		shardingConfig: envConfig.TableSharding,
		config: TableRouterConfig{
			PreCreateNext:      true, // pre-creation is on by default
			PreCreateTrigger:   0,    // pre-create the next period as soon as the current-period table is used
			MaxPreCreatePeriod: 1,    // pre-create at most 2 periods
		},
		tableSchemas: make(map[string]*TableSchema),
		existsCache:  make(map[string]bool),
	}

	// Initialize the table schema definitions
	tr.initTableSchemas()
	return tr
}

// initTableSchemas initializes the table schema definitions
func (tr *TableRouter) initTableSchemas() {
	// Events table schema
	tr.tableSchemas["events"] = &TableSchema{
		BaseTable: "events",
		Columns: []ColumnDef{
			{Name: "id", Type: "BIGSERIAL", Constraints: "PRIMARY KEY"},
			{Name: "event_id", Type: "VARCHAR(64)", Constraints: "NOT NULL"},
			{Name: "kind", Type: "INTEGER", Constraints: "NOT NULL"},
			{Name: "pubkey", Type: "VARCHAR(64)", Constraints: "NOT NULL"},
			{Name: "created_at", Type: "BIGINT", Constraints: "NOT NULL"},
			{Name: "content", Type: "TEXT", Constraints: ""},
			{Name: "signature", Type: "VARCHAR(128)", Constraints: "NOT NULL"},
			{Name: "tags", Type: "TEXT[]", Constraints: ""},
			{Name: "published_at", Type: "BIGINT", Constraints: "NOT NULL"},
			{Name: "updated_at", Type: "BIGINT", Constraints: ""},
			{Name: "deleted_at", Type: "BIGINT", Constraints: ""},
		},
		Indexes: []IndexDef{
			{Name: "idx_%s_event_id", Columns: "(event_id)"},
			{Name: "idx_%s_pubkey", Columns: "(pubkey)"},
			{Name: "idx_%s_kind", Columns: "(kind)"},
			{Name: "idx_%s_published_at", Columns: "(published_at DESC)"},
		},
	}

	// Posts table schema
	tr.tableSchemas["posts"] = &TableSchema{
		BaseTable: "posts",
		Columns: []ColumnDef{
			{Name: "id", Type: "BIGSERIAL", Constraints: "PRIMARY KEY"},
			{Name: "event_id", Type: "VARCHAR(64)", Constraints: "NOT NULL"},
			{Name: "author_pubkey", Type: "VARCHAR(64)", Constraints: "NOT NULL"},
			{Name: "content", Type: "TEXT", Constraints: "NOT NULL DEFAULT ''"},
			{Name: "article_info", Type: "JSONB", Constraints: ""},
			{Name: "media_list", Type: "JSONB", Constraints: ""},
			{Name: "remind_pubkeys", Type: "TEXT[]", Constraints: ""},
			{Name: "visibility", Type: "JSONB", Constraints: ""},
			{Name: "published_at", Type: "BIGINT", Constraints: "NOT NULL"},
			{Name: "updated_at", Type: "BIGINT", Constraints: ""},
			{Name: "deleted_at", Type: "BIGINT", Constraints: ""},
		},
		Indexes: []IndexDef{
			{Name: "idx_%s_event_id", Columns: "(event_id)"},
			{Name: "idx_%s_author_pubkey", Columns: "(author_pubkey)"},
			{Name: "idx_%s_published_at", Columns: "(published_at DESC)"},
			{Name: "idx_%s_author_published", Columns: "(author_pubkey, published_at DESC)"},
			{Name: "idx_%s_deleted_at", Columns: "(deleted_at)", Condition: "WHERE deleted_at IS NOT NULL"},
		},
	}

	// PostInteractions table schema
	tr.tableSchemas["post_interactions"] = &TableSchema{
		BaseTable: "post_interactions",
		Columns: []ColumnDef{
			{Name: "id", Type: "BIGSERIAL", Constraints: "PRIMARY KEY"},
			{Name: "event_id", Type: "VARCHAR(64)", Constraints: "NOT NULL"},
			{Name: "root_post_id", Type: "VARCHAR(64)", Constraints: "NOT NULL"},
			{Name: "parent_event_id", Type: "VARCHAR(64)", Constraints: ""},
			{Name: "author_pubkey", Type: "VARCHAR(64)", Constraints: "NOT NULL"},
			{Name: "root_pubkey", Type: "VARCHAR(64)", Constraints: "NOT NULL"},
			{Name: "parent_pubkey", Type: "VARCHAR(64)", Constraints: ""},
			{Name: "type", Type: "VARCHAR(50)", Constraints: "NOT NULL"},
			{Name: "content", Type: "TEXT", Constraints: ""},
			{Name: "media_list", Type: "JSONB", Constraints: ""},
			{Name: "interacted_at", Type: "BIGINT", Constraints: "NOT NULL"},
			{Name: "updated_at", Type: "BIGINT", Constraints: ""},
			{Name: "deleted_at", Type: "BIGINT", Constraints: ""},
		},
		Indexes: []IndexDef{
			{Name: "idx_%s_event_id", Columns: "(event_id)"},
			{Name: "idx_%s_root_post_id", Columns: "(root_post_id)"},
			{Name: "idx_%s_author_pubkey", Columns: "(author_pubkey)"},
			{Name: "idx_%s_type", Columns: "(type)"},
			{Name: "idx_%s_interacted_at", Columns: "(interacted_at DESC)"},
			{Name: "idx_%s_parent_event_id", Columns: "(parent_event_id)", Condition: "WHERE parent_event_id IS NOT NULL"},
		},
	}
}

// GetTableSuffix returns the table suffix for a timestamp (YYYYMM format)
func (tr *TableRouter) GetTableSuffix(timestamp int64) string {
	// Choose the shard calculation method according to the strategy
	if tr.shardingConfig.Strategy == "dynamic" {
		return tr.getDynamicTableSuffix(timestamp)
	} else {
		return tr.getStaticTableSuffix(timestamp)
	}
}

// getStaticTableSuffix is the static strategy: shard by February and August
func (tr *TableRouter) getStaticTableSuffix(timestamp int64) string {
	// Convert the 13-digit millisecond timestamp to a time
	t := time.UnixMilli(timestamp)

	// Get the year and month
	year := t.Year()
	month := int(t.Month())

	// Group into 6-month periods:
	// period 202502: February to July (Feb 1 to Jul 31)
	// period 202508: August to January (Aug 1 to Jan 31 of the next year)
	if month >= 2 && month <= 7 {
		// February to July belong to period 202502
		return fmt.Sprintf("%d02", year)
	} else {
		// August to December and January of the next year belong to period 202508
		if month >= 8 {
			// August to December belong to period 202508 of the same year
			return fmt.Sprintf("%d08", year)
		} else {
			// January belongs to period 202508 of the previous year
			return fmt.Sprintf("%d08", year-1)
		}
	}
}

// getDynamicTableSuffix is the dynamic strategy: shard periods are calculated from the system start time
func (tr *TableRouter) getDynamicTableSuffix(timestamp int64) string {
	t := time.UnixMilli(timestamp)

	// Calculate how many months have passed since the start month
	monthsSinceStart := (t.Year()-tr.shardingConfig.StartYear)*12 + int(t.Month()) - tr.shardingConfig.StartMonth

	// Calculate which period (counting from 0) we are in
	periodIndex := monthsSinceStart / tr.shardingConfig.PeriodMonths

	// If the time is earlier than the start time, assign it to the start period
	if monthsSinceStart < 0 {
		periodIndex = 0
	}

	// Calculate the start month of the period
	startMonth := tr.shardingConfig.StartMonth + (periodIndex * tr.shardingConfig.PeriodMonths)
	startYear := tr.shardingConfig.StartYear + (startMonth-1)/12
	startMonth = ((startMonth - 1) % 12) + 1

	return fmt.Sprintf("%d%02d", startYear, startMonth)
}

// GetTableName returns the full table name
func (tr *TableRouter) GetTableName(baseTable string, timestamp int64) string {
	suffix := tr.GetTableSuffix(timestamp)
	return fmt.Sprintf("%s_%s", baseTable, suffix)
}

// EnsureTableExists makes sure the table exists, creates it if not, and smartly pre-creates the next-period table
func (tr *TableRouter) EnsureTableExists(baseTable string, timestamp int64) error {
	tableName := tr.GetTableName(baseTable, timestamp)
	currentPeriod := tr.GetTableSuffix(timestamp)

	// Check the cache first
	tr.mutex.RLock()
	if tr.tables[tableName] {
		// Check whether pre-creation needs to be triggered
		shouldPreCreate := tr.shouldPreCreateNext(baseTable, timestamp)
		tr.mutex.RUnlock()

		if shouldPreCreate {
			// Pre-create the next-period table asynchronously
			go tr.preCreateNextPeriod(baseTable, timestamp)
		}
		return nil
	}
	tr.mutex.RUnlock()

	// Take the write lock to create the table
	tr.mutex.Lock()
	defer tr.mutex.Unlock()

	// Double check to avoid concurrent creation
	if tr.tables[tableName] {
		return nil
	}

	// Check whether the table really exists
	if tr.tableExistsInDB(tableName) {
		tr.tables[tableName] = true
		tr.updateCurrentPeriod(currentPeriod)
		return nil
	}

	// Create the table
	if err := tr.createTable(baseTable, tableName); err != nil {
		// Returned to the caller, which logs it once (the request's ERROR line, or start-up).
		log.Debugf("failed to create table %s: %v", tableName, err)
		return err
	}

	// Mark as created
	tr.tables[tableName] = true
	tr.updateCurrentPeriod(currentPeriod)
	log.Infof("created table: %s", tableName)

	// Check whether the next period needs to be pre-created (checked right after a new table is created)
	if tr.shouldPreCreateNext(baseTable, timestamp) {
		// Pre-create the next-period table asynchronously
		go tr.preCreateNextPeriod(baseTable, timestamp)
	}

	return nil
}

// tableExistsInDB is faster: it hits the system catalog index and avoids information_schema / COUNT(*)
func (tr *TableRouter) tableExistsInDB(tableName string) bool {
	tr.mu.RLock()
	if v, ok := tr.existsCache[tableName]; ok {
		tr.mu.RUnlock()
		return v
	}
	tr.mu.RUnlock()

	var exists bool
	err := tr.db.Raw(`
		SELECT EXISTS (
			SELECT 1
			FROM pg_catalog.pg_class c
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE c.relname = ?
			  AND n.nspname = current_schema()
			  AND c.relkind IN ('r','p')  -- r: ordinary table, p: partitioned table
		)
	`, tableName).Scan(&exists).Error
	if err != nil {
		// Checked for every table of every cross-shard query: one line per interval during a database outage.
		if ok, heldBack := tableExistsLogLimiter.Allow(); ok {
			log.Warnf("table existence check failed, table treated as missing: table=%s, held_back=%d: %v", tableName, heldBack, err)
		}
		return false
	}

	// Cache only "exists": sharded tables are created lazily per period at run time, and once "does not exist" is cached, tables created later
	// would be skipped by cross-shard queries until the process restarts - this is why a feed stayed empty after posts_202608 was created on a fresh database.
	// When the table does not exist, pg_catalog is queried every time, at the cost of one very light catalog query.
	if exists {
		tr.markTableExists(tableName)
	}
	return exists
}

// markTableExists records the table in the existence cache (also call it after a table is created successfully, otherwise the read path has to wait for the next catalog query).
func (tr *TableRouter) markTableExists(tableName string) {
	tr.mu.Lock()
	if tr.existsCache == nil {
		tr.existsCache = make(map[string]bool)
	}
	tr.existsCache[tableName] = true
	tr.mu.Unlock()
}

// TableExistsInDB checks whether the table exists in the database (public method)
func (tr *TableRouter) TableExistsInDB(tableName string) bool {
	return tr.tableExistsInDB(tableName)
}

// createTable creates a sharded table
func (tr *TableRouter) createTable(baseTable, tableName string) error {
	// Get the table schema definition from the configuration
	schema, exists := tr.tableSchemas[baseTable]
	if !exists {
		return fmt.Errorf("unsupported table: %s", baseTable)
	}

	// Generate the DDL
	ddl := tr.generateDDL(schema, tableName)

	// Execute the DDL
	if err := tr.db.Exec(ddl).Error; err != nil {
		return err
	}

	// Create the indexes
	if err := tr.createIndexes(schema, tableName); err != nil {
		log.Warnf("failed to create indexes for %s: %v", tableName, err)
		// A failure to create indexes does not fail table creation
	}

	tr.markTableExists(tableName)
	return nil
}

// generateDDL generates the DDL statement of the table
func (tr *TableRouter) generateDDL(schema *TableSchema, tableName string) string {
	var columnDefs []string

	for _, col := range schema.Columns {
		colDef := fmt.Sprintf("    %s %s", col.Name, col.Type)
		if col.Constraints != "" {
			colDef += " " + col.Constraints
		}
		columnDefs = append(columnDefs, colDef)
	}

	return fmt.Sprintf(`
CREATE TABLE IF NOT EXISTS %s (
%s
);`, tableName, strings.Join(columnDefs, ",\n"))
}

// createIndexes creates the indexes
func (tr *TableRouter) createIndexes(schema *TableSchema, tableName string) error {
	for _, idx := range schema.Indexes {
		indexName := fmt.Sprintf(idx.Name, tableName)
		indexSQL := fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s ON %s %s",
			indexName, tableName, idx.Columns)

		if idx.Condition != "" {
			indexSQL += " " + idx.Condition
		}

		if err := tr.db.Exec(indexSQL).Error; err != nil {
			log.Warnf("failed to create index: %s, error: %v", indexSQL, err)
			// Continue creating the other indexes
		}
	}

	return nil
}

// GetAllTablesInPeriod returns all table names within the given time range
func (tr *TableRouter) GetAllTablesInPeriod(baseTable string, startTime, endTime int64) []string {
	var tables []string

	// Get the configured number of months per period
	periodMonths := tr.shardingConfig.PeriodMonths
	if periodMonths <= 0 {
		periodMonths = 6 // default 6 months
	}
	onePeriodLater := time.UnixMilli(endTime).AddDate(0, periodMonths, 0).UnixMilli()

	// Iterate over the time range in configured periods
	current := startTime
	for current <= onePeriodLater {
		tableName := tr.GetTableName(baseTable, current)

		// Avoid duplicates
		found := false
		for _, existing := range tables {
			if existing == tableName {
				found = true
				break
			}
		}

		if !found {
			tables = append(tables, tableName)
		}

		// Add the configured number of months per period
		t := time.UnixMilli(current)
		t = t.AddDate(0, periodMonths, 0)
		current = t.UnixMilli()
	}

	return tables
}

// InitializeTables initializes the required tables (current period + pre-creates the next 2 periods)
func (tr *TableRouter) InitializeTables() error {
	now := time.Now().UnixMilli()

	log.Infof("Initializing sharded tables with immediate pre-creation")
	log.Infof("Pre-create trigger: %d days (immediate), Max pre-create periods: %d",
		tr.config.PreCreateTrigger, tr.config.MaxPreCreatePeriod)

	// Get all tables that need sharding from the configuration
	var baseTables []string
	for baseTable := range tr.tableSchemas {
		baseTables = append(baseTables, baseTable)
	}

	// Create the tables of the current period and the next 2 periods
	for _, baseTable := range baseTables {
		// 1. Create the current-period table
		if err := tr.EnsureTableExists(baseTable, now); err != nil {
			return fmt.Errorf("failed to create current period table for %s: %v", baseTable, err)
		}

		// 2. Immediately pre-create the tables of the next 2 periods
		tr.preCreateNextPeriodsSync(baseTable, now)
	}

	log.Infof("Current period and next periods tables initialized successfully")
	return nil
}

// CrossShardQueryConfig is the cross-shard query configuration
type CrossShardQueryConfig struct {
	BaseTable   string // base table name (posts, events, post_interactions)
	TimeColumn  string // time column name (published_at, interacted_at, created_at)
	StartTime   *int64 // start time (optional, millisecond timestamp)
	EndTime     *int64 // end time (optional, millisecond timestamp)
	Direction   string // query direction ("asc", "desc", "smart")
	MaxTables   int    // maximum number of tables to query
	OrderByTime bool   // whether to order by time
}

// CrossShardQueryResult is the cross-shard query result
type CrossShardQueryResult struct {
	TableName string      // table name
	Records   interface{} // query result
	Error     error       // query error
}

// GetQueryTables returns the list of tables to query for the given conditions (sorted by priority)
func (tr *TableRouter) GetQueryTables(config CrossShardQueryConfig) []string {
	var tables []string

	// Determine the time range of the query
	now := time.Now().UnixMilli()
	startTime := now
	endTime := now

	if config.StartTime != nil {
		startTime = *config.StartTime
	}
	if config.EndTime != nil {
		endTime = *config.EndTime
	}

	// Make sure startTime <= endTime
	if startTime > endTime {
		startTime, endTime = endTime, startTime
	}

	// Decide the table query order by direction
	switch config.Direction {
	case "asc":
		// Oldest to newest: start from the table of startTime
		tables = tr.getTablesInTimeRange(config.BaseTable, startTime, endTime, true)
	case "desc":
		// Newest to oldest: start from the table of endTime
		tables = tr.getTablesInTimeRange(config.BaseTable, startTime, endTime, false)
	case "smart":
		// Smart mode: optimize the order for the query scenario
		tables = tr.getTablesSmartOrder(config.BaseTable, startTime, endTime)
	default:
		// Default: newest to oldest
		tables = tr.getTablesInTimeRange(config.BaseTable, startTime, endTime, false)
	}

	// Limit the number of tables
	if config.MaxTables > 0 && len(tables) > config.MaxTables {
		tables = tables[:config.MaxTables]
	}

	return tables
}

// getTablesInTimeRange returns the tables within the time range, in ascending or descending order. Every month of the
// range is visited, so every shard period that overlaps it is included whatever the strategy or period length (stepping
// six months from an arbitrary day could jump over the first or the last period of the range). At most 20 tables are
// returned, starting from the start of the walk.
func (tr *TableRouter) getTablesInTimeRange(baseTable string, startTime, endTime int64, ascending bool) []string {
	const maxTables = 20
	const maxMonths = 1200 // a range starting at 0 must not loop for ever

	var tables []string
	tableSet := make(map[string]bool) // used for de-duplication

	start := time.UnixMilli(startTime)
	end := time.UnixMilli(endTime)
	month := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, start.Location())

	for i := 0; i < maxMonths && !month.After(end); i++ {
		tableName := tr.GetTableName(baseTable, month.UnixMilli())
		if !tableSet[tableName] {
			tables = append(tables, tableName)
			tableSet[tableName] = true
		}

		month = month.AddDate(0, 1, 0)
	}

	if !ascending {
		slices.Reverse(tables)
	}

	if len(tables) > maxTables {
		tables = tables[:maxTables]
	}

	return tables
}

// getTablesSmartOrder is the smart ordering: tables that are likely to hold more data are queried first
func (tr *TableRouter) getTablesSmartOrder(baseTable string, startTime, endTime int64) []string {
	// Get all related tables first
	allTables := tr.getTablesInTimeRange(baseTable, startTime, endTime, false)

	// TODO: smarter ordering logic can be added here, for example:
	// 1. order by the amount of data in the table
	// 2. order by recent access frequency
	// 3. order by table creation time

	// Current simple implementation: newer tables first
	return allTables
}

// tableExistsLogLimiter bounds the WARN lines of failed table existence checks.
var tableExistsLogLimiter = log.NewLimiter(10 * time.Second)

// shardFailures collects the tables of one cross-shard query that failed with an error other than "record not found"
// (a table that does not hold the row is an answer, not a failure), so that the query writes one line, not one per table.
type shardFailures struct {
	tables []string
	first  error
}

func (f *shardFailures) add(table string, err error) {
	if err == nil || errors.Is(err, gorm.ErrRecordNotFound) {
		return
	}
	f.tables = append(f.tables, table)
	if f.first == nil {
		f.first = err
	}
}

// log writes the one ERROR line of a query whose tables failed. The per-table errors stay in the results / are
// skipped as before, so this is the only place where they are logged.
func (f *shardFailures) log(query string, total int) {
	if len(f.tables) == 0 {
		return
	}
	log.Errorf("%s: %d of %d tables failed, tables=%s, first error: %v",
		query, len(f.tables), total, strings.Join(f.tables, ","), f.first)
}

// CrossShardQuery is the generic method that runs a cross-shard query
func (tr *TableRouter) CrossShardQuery(
	ctx context.Context,
	db *gorm.DB,
	config CrossShardQueryConfig,
	queryFunc func(tableName string, db *gorm.DB) (interface{}, error),
) ([]CrossShardQueryResult, error) {

	tables := tr.GetQueryTables(config)
	results := make([]CrossShardQueryResult, 0, len(tables))
	var failures shardFailures

	for _, tableName := range tables {
		// Check whether the table exists
		if !tr.TableExistsInDB(tableName) {
			log.Debugf("cross-shard query: table %s does not exist, skipped", tableName)
			continue
		}

		// Execute the query
		records, err := queryFunc(tableName, db.WithContext(ctx))

		result := CrossShardQueryResult{
			TableName: tableName,
			Records:   records,
			Error:     err,
		}

		failures.add(tableName, err)
		results = append(results, result)
	}

	failures.log("cross-shard query", len(tables))
	log.Debugf("cross-shard query: tables=%d, queried=%d, failed=%d", len(tables), len(results), len(failures.tables))
	return results, nil
}

// CrossShardQueryWithLimit runs a cross-shard query with a limit (stops once the requested number is found)
func (tr *TableRouter) CrossShardQueryWithLimit(
	ctx context.Context,
	db *gorm.DB,
	config CrossShardQueryConfig,
	limit int,
	queryFunc func(tableName string, db *gorm.DB, remainingLimit int) (interface{}, int, error), // returns: result, actual count, error
) ([]interface{}, error) {

	tables := tr.GetQueryTables(config)
	var allResults []interface{}
	remainingLimit := limit
	var failures shardFailures

	for _, tableName := range tables {
		if remainingLimit <= 0 {
			break // enough records found
		}

		// Check whether the table exists
		if !tr.TableExistsInDB(tableName) {
			log.Debugf("cross-shard query with limit: table %s does not exist, skipped", tableName)
			continue
		}

		// Execute the query
		records, actualCount, err := queryFunc(tableName, db.WithContext(ctx), remainingLimit)

		if err != nil {
			failures.add(tableName, err)
			continue // a failed query on one table does not affect the other tables
		}

		if records != nil {
			allResults = append(allResults, records)
			remainingLimit -= actualCount
		}
	}

	failures.log("cross-shard query with limit", len(tables))
	log.Debugf("cross-shard query with limit: tables=%d, results=%d, remaining_limit=%d, failed=%d",
		len(tables), len(allResults), remainingLimit, len(failures.tables))
	return allResults, nil
}

// shouldPreCreateNext decides whether the next-period table should be pre-created
func (tr *TableRouter) shouldPreCreateNext(baseTable string, timestamp int64) bool {
	if !tr.config.PreCreateNext {
		return false
	}

	currentPeriod := tr.GetTableSuffix(timestamp)
	preCreateKey := fmt.Sprintf("%s_%s", baseTable, currentPeriod)

	// If it was already pre-created, do not create it again
	if tr.preCreateNext[preCreateKey] {
		return false
	}

	// Calculate how many days of the current period have been used
	periodStart := tr.getPeriodStartTime(timestamp)
	daysSinceStart := int((timestamp - periodStart) / (24 * 60 * 60 * 1000))

	// If the usage time exceeds the threshold, trigger pre-creation
	return daysSinceStart >= tr.config.PreCreateTrigger
}

// preCreateNextPeriod pre-creates the next-period tables (runs asynchronously)
func (tr *TableRouter) preCreateNextPeriod(baseTable string, currentTimestamp int64) {
	currentPeriod := tr.GetTableSuffix(currentTimestamp)
	preCreateKey := fmt.Sprintf("%s_%s", baseTable, currentPeriod)

	tr.mutex.Lock()
	// Check again whether it is already marked as pre-created
	if tr.preCreateNext[preCreateKey] {
		tr.mutex.Unlock()
		return
	}
	// Mark as being pre-created to avoid triggering it again
	tr.preCreateNext[preCreateKey] = true
	tr.mutex.Unlock()

	// Calculate the timestamp of the next period
	nextPeriodTime := tr.getNextPeriodTime(currentTimestamp)

	for i := 1; i <= tr.config.MaxPreCreatePeriod; i++ {
		// Calculate the i-th future period
		futureTime := tr.addPeriods(nextPeriodTime, i-1)
		nextTableName := tr.GetTableName(baseTable, futureTime)

		// Check whether it already exists
		tr.mutex.RLock()
		exists := tr.tables[nextTableName]
		tr.mutex.RUnlock()

		if exists {
			continue
		}

		// Create the next-period table
		log.Infof("pre-creating next period table: %s", nextTableName)
		if err := tr.createTable(baseTable, nextTableName); err != nil {
			log.Errorf("failed to pre-create table %s: %v", nextTableName, err)
			break // if creation fails, stop pre-creating the following tables
		}

		// Mark as created
		tr.mutex.Lock()
		tr.tables[nextTableName] = true
		tr.mutex.Unlock()

		log.Infof("successfully pre-created table: %s", nextTableName)
	}
}

// preCreateNextPeriodsSync synchronously pre-creates the tables of the next few periods (used for initialization)
func (tr *TableRouter) preCreateNextPeriodsSync(baseTable string, currentTimestamp int64) {
	currentPeriod := tr.GetTableSuffix(currentTimestamp)
	preCreateKey := fmt.Sprintf("%s_%s", baseTable, currentPeriod)

	// Mark as being pre-created to avoid triggering it again
	tr.mutex.Lock()
	tr.preCreateNext[preCreateKey] = true
	tr.mutex.Unlock()

	// Calculate the timestamp of the next period
	nextPeriodTime := tr.getNextPeriodTime(currentTimestamp)

	for i := 1; i <= tr.config.MaxPreCreatePeriod; i++ {
		// Calculate the i-th future period
		futureTime := tr.addPeriods(nextPeriodTime, i-1)
		nextTableName := tr.GetTableName(baseTable, futureTime)

		// Check whether it already exists
		tr.mutex.RLock()
		exists := tr.tables[nextTableName]
		tr.mutex.RUnlock()

		if exists {
			continue
		}

		// Create the next-period table
		log.Infof("initializing next period table: %s", nextTableName)
		if err := tr.createTable(baseTable, nextTableName); err != nil {
			log.Errorf("failed to initialize table %s: %v", nextTableName, err)
			break // if creation fails, stop pre-creating the following tables
		}

		// Mark as created
		tr.mutex.Lock()
		tr.tables[nextTableName] = true
		tr.mutex.Unlock()

		log.Infof("successfully initialized table: %s", nextTableName)
	}
}

// updateCurrentPeriod updates the period currently in use
func (tr *TableRouter) updateCurrentPeriod(period string) {
	if tr.currentPeriod != period {
		tr.currentPeriod = period
		log.Infof("switched to new period: %s", period)
	}
}

// getPeriodStartTime returns the start time of the period that contains the given timestamp
func (tr *TableRouter) getPeriodStartTime(timestamp int64) int64 {
	if tr.shardingConfig.Strategy == "dynamic" {
		return tr.getDynamicPeriodStartTime(timestamp)
	} else {
		return tr.getStaticPeriodStartTime(timestamp)
	}
}

// getStaticPeriodStartTime is the period start time of the static strategy
func (tr *TableRouter) getStaticPeriodStartTime(timestamp int64) int64 {
	t := time.UnixMilli(timestamp)
	year := t.Year()
	month := int(t.Month())

	var startTime time.Time
	if month <= 2 {
		// Currently in the February period (September of the previous year to February of this year)
		startTime = time.Date(year-1, 9, 1, 0, 0, 0, 0, time.UTC)
	} else if month <= 8 {
		// Currently in the August period (March to August of this year)
		startTime = time.Date(year, 3, 1, 0, 0, 0, 0, time.UTC)
	} else {
		// Currently in the February period of the next year (September of this year to February of next year)
		startTime = time.Date(year, 9, 1, 0, 0, 0, 0, time.UTC)
	}

	return startTime.UnixMilli()
}

// getDynamicPeriodStartTime is the period start time of the dynamic strategy
func (tr *TableRouter) getDynamicPeriodStartTime(timestamp int64) int64 {
	t := time.UnixMilli(timestamp)

	// Calculate how many months have passed since the start month
	monthsSinceStart := (t.Year()-tr.shardingConfig.StartYear)*12 + int(t.Month()) - tr.shardingConfig.StartMonth

	// Calculate which period (counting from 0) we are in
	periodIndex := monthsSinceStart / tr.shardingConfig.PeriodMonths

	// If the time is earlier than the start time, assign it to the start period
	if monthsSinceStart < 0 {
		periodIndex = 0
	}

	// Calculate the start month of the period
	startMonth := tr.shardingConfig.StartMonth + (periodIndex * tr.shardingConfig.PeriodMonths)
	startYear := tr.shardingConfig.StartYear + (startMonth-1)/12
	startMonth = ((startMonth - 1) % 12) + 1

	startTime := time.Date(startYear, time.Month(startMonth), 1, 0, 0, 0, 0, time.UTC)
	return startTime.UnixMilli()
}

// getNextPeriodTime returns the start time of the next period
func (tr *TableRouter) getNextPeriodTime(timestamp int64) int64 {
	if tr.shardingConfig.Strategy == "dynamic" {
		return tr.getDynamicNextPeriodTime(timestamp)
	} else {
		return tr.getStaticNextPeriodTime(timestamp)
	}
}

// getStaticNextPeriodTime is the next-period start time of the static strategy
func (tr *TableRouter) getStaticNextPeriodTime(timestamp int64) int64 {
	t := time.UnixMilli(timestamp)
	year := t.Year()
	month := int(t.Month())

	var nextTime time.Time
	if month <= 2 {
		// Currently in the February period; the next one is the August period
		nextTime = time.Date(year, 8, 1, 0, 0, 0, 0, time.UTC)
	} else if month <= 8 {
		// Currently in the August period; the next one is the February period of the next year
		nextTime = time.Date(year+1, 2, 1, 0, 0, 0, 0, time.UTC)
	} else {
		// Currently in the February period (across the year boundary); the next one is the August period of the same year
		nextTime = time.Date(year+1, 2, 1, 0, 0, 0, 0, time.UTC)
	}

	return nextTime.UnixMilli()
}

// getDynamicNextPeriodTime is the next-period start time of the dynamic strategy
func (tr *TableRouter) getDynamicNextPeriodTime(timestamp int64) int64 {
	// Get the start time of the current period
	currentPeriodStart := tr.getDynamicPeriodStartTime(timestamp)

	// Add the number of months of one period
	startTime := time.UnixMilli(currentPeriodStart)
	nextTime := startTime.AddDate(0, tr.shardingConfig.PeriodMonths, 0)

	return nextTime.UnixMilli()
}

// addPeriods adds N periods to the given time
func (tr *TableRouter) addPeriods(baseTime int64, periods int) int64 {
	t := time.UnixMilli(baseTime)

	// Calculate with the configured number of months per period
	periodMonths := tr.shardingConfig.PeriodMonths
	if periodMonths <= 0 {
		periodMonths = 6 // default 6 months
	}

	// Add N * periodMonths months
	totalMonths := periods * periodMonths
	t = t.AddDate(0, totalMonths, 0)

	return t.UnixMilli()
}
