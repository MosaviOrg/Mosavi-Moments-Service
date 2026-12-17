package repo

import (
	"sort"
	"strings"
	"time"
)

// friendsViewScopeCondition filters the friends feed by each author's "friends may see the last N days" setting.
// Authors with the same number of days form one group: the no-limit group (0) becomes author_pubkey IN ?, the others
// (author_pubkey IN ? AND published_at >= ?); the groups are joined with OR.
// Authors missing from friendCfgMap count as 0 (no limit), the default of the privacy settings. The start time is
// computed as in GetUserPosts.
func friendsViewScopeCondition(friendList []string, friendCfgMap map[string]int, now time.Time) (string, []interface{}) {
	groups := make(map[int][]string)
	for _, pubkey := range friendList {
		days := friendCfgMap[pubkey]
		if days < 0 {
			days = 0
		}

		groups[days] = append(groups[days], pubkey)
	}

	if len(groups) == 0 {
		return "1 = 0", nil
	}

	daysList := make([]int, 0, len(groups))
	for days := range groups {
		daysList = append(daysList, days)
	}

	sort.Ints(daysList)

	conds := make([]string, 0, len(daysList))
	args := make([]interface{}, 0, 2*len(daysList))

	for _, days := range daysList {
		if days == 0 {
			conds = append(conds, "author_pubkey IN ?")
			args = append(args, groups[days])

			continue
		}

		conds = append(conds, "(author_pubkey IN ? AND published_at >= ?)")
		args = append(args, groups[days], now.AddDate(0, 0, -days).UnixMilli())
	}

	return "(" + strings.Join(conds, " OR ") + ")", args
}
