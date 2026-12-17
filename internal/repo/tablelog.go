package repo

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"gorm.io/gorm"
)

// tableFailures collects the tables of one multi-table query (a loop or a fan-out over shard tables) that failed, so
// that the query writes one line with the failed tables and the first error instead of one line per table: a database
// outage would otherwise repeat a line for every table of every request. "record not found" is an answer, not a
// failure. Use it where the per-table errors are handled (skipped, partial results); an error that is returned is
// logged by the caller.
type tableFailures struct {
	tables []string
	first  error
}

// add records a failed table; nil and gorm.ErrRecordNotFound are ignored.
func (f *tableFailures) add(table string, err error) {
	if err == nil || errors.Is(err, gorm.ErrRecordNotFound) {
		return
	}
	f.tables = append(f.tables, table)
	if f.first == nil {
		f.first = err
	}
}

// count returns the number of failed tables.
func (f *tableFailures) count() int {
	return len(f.tables)
}

// firstError returns the first recorded error (nil if none).
func (f *tableFailures) firstError() error {
	return f.first
}

// log writes the one line of a query whose tables failed: ERROR (a database fault), or DEBUG when the query was
// canceled by its context (the client went away). The message is format/args (what was queried, with its ids)
// followed by the failed and total table counts, the failed tables and the first error. Nothing is written when no
// table failed.
func (f *tableFailures) log(total int, format string, args ...interface{}) {
	if len(f.tables) == 0 {
		return
	}
	what := fmt.Sprintf(format, args...)
	if errors.Is(f.first, context.Canceled) {
		log.Debugf("%s: canceled, %d of %d tables not queried, tables=%s: %v",
			what, len(f.tables), total, strings.Join(f.tables, ","), f.first)
		return
	}
	log.Errorf("%s: %d of %d tables failed, tables=%s, first error: %v",
		what, len(f.tables), total, strings.Join(f.tables, ","), f.first)
}
