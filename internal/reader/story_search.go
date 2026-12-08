// SPDX-License-Identifier: AGPL-3.0-or-later

package reader

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

const storySearchView = "search"

func validStorySearchStatus(status string) bool {
	return status == "" || storyStatusClause(status) != ""
}

func storyStatusClause(status string) string {
	switch status {
	case "unread":
		return " AND coalesce(st.read,0)=0 AND coalesce(st.skipped,0)=0"
	case "read":
		return " AND coalesce(st.read,0)=1"
	case "saved":
		return " AND coalesce(st.saved,0)=1"
	case "skipped":
		return " AND coalesce(st.skipped,0)=1"
	default:
		return ""
	}
}

func validateStoryQuery(query string) error {
	if !utf8.ValidString(query) || strings.ContainsFunc(query, func(r rune) bool {
		return unicode.IsControl(r) && !unicode.IsSpace(r)
	}) {
		return errors.New("enter valid search text")
	}
	if len(strings.Fields(query)) > 16 {
		return errors.New("use up to 16 search words")
	}
	return nil
}

func storyQueryWhere(where string, args []any, query string) (string, []any) {
	for _, term := range strings.Fields(query) {
		where += ` AND (instr(lower(e.title || ' ' || e.body || ' ' || f.title),lower(?))>0 OR EXISTS(
 SELECT 1 FROM json_each(` + entryTopics + `) WHERE type='text' AND instr(lower(value),lower(?))>0
) OR EXISTS(
 SELECT 1 FROM article_copies c WHERE c.entry_id=e.id AND c.user_id=st.user_id AND instr(lower(c.body),lower(?))>0))`
		args = append(args, term, term, term)
	}
	return where, args
}
