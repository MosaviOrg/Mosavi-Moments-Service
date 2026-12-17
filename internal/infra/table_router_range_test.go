package infra

import (
	"strings"
	"testing"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
)

// Every shard period that overlaps the range is returned, also when the range starts late in a period or the period is
// not six months long (stepping six months from the start day used to miss the last or the first period).
func TestTablesInTimeRangeCoversEveryPeriod(t *testing.T) {
	ms := func(y int, m time.Month, d int) int64 { return time.Date(y, m, d, 12, 0, 0, 0, time.Local).UnixMilli() }

	cases := []struct {
		name       string
		sharding   config.TableSharding
		start, end int64
		ascending  string
	}{
		{
			name:     "dynamic 6 months, range ends early in the next period",
			sharding: config.TableSharding{Strategy: "dynamic", StartYear: 2024, StartMonth: 1, PeriodMonths: 6},
			start:    ms(2026, 6, 20), end: ms(2026, 12, 17),
			ascending: "posts_202601,posts_202607",
		},
		{
			name:     "dynamic 3 months",
			sharding: config.TableSharding{Strategy: "dynamic", StartYear: 2024, StartMonth: 1, PeriodMonths: 3},
			start:    ms(2026, 1, 15), end: ms(2026, 7, 10),
			ascending: "posts_202601,posts_202604,posts_202607",
		},
		{
			name:     "static February / August periods",
			sharding: config.TableSharding{Strategy: "static"},
			start:    ms(2026, 1, 20), end: ms(2026, 3, 10),
			ascending: "posts_202508,posts_202602",
		},
		{
			name:     "one day",
			sharding: config.TableSharding{Strategy: "dynamic", StartYear: 2024, StartMonth: 1, PeriodMonths: 6},
			start:    ms(2026, 3, 1), end: ms(2026, 3, 1),
			ascending: "posts_202601",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := NewTableRouter(nil, config.Env{TableSharding: tc.sharding})

			if got := strings.Join(tr.getTablesInTimeRange("posts", tc.start, tc.end, true), ","); got != tc.ascending {
				t.Fatalf("ascending = %s, want %s", got, tc.ascending)
			}

			parts := strings.Split(tc.ascending, ",")
			for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
				parts[i], parts[j] = parts[j], parts[i]
			}

			if got := strings.Join(tr.getTablesInTimeRange("posts", tc.start, tc.end, false), ","); got != strings.Join(parts, ",") {
				t.Fatalf("descending = %s, want %s", got, strings.Join(parts, ","))
			}
		})
	}
}
