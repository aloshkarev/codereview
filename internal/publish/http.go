package publish

import (
	"errors"
	"regexp"
	"strings"

	"gitlab.local/tools/codereview/internal/vcs/gitlab"
)

var (
	lineWord = regexp.MustCompile(`(?i)\bline\b`)
	diffWord = regexp.MustCompile(`(?i)\bdiff\b`)
)

func statusOf(err error) (code int, op string, ok bool) {
	var se *gitlab.StatusError
	if errors.As(err, &se) && se != nil {
		return se.StatusCode, se.Op, se.StatusCode != 0
	}
	return 0, "", false
}

// isLineNotInDiff is true only for HTTP 400 whose message names a line and a
// diff (or GitLab's line_code phrasing). A 429 is never classified this way.
func isLineNotInDiff(err error) bool {
	code, _, ok := statusOf(err)
	if !ok || code != 400 {
		return false
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "line_code") {
		return strings.Contains(msg, "diff") || strings.Contains(msg, "valid") || strings.Contains(msg, "blank")
	}
	return lineWord.MatchString(msg) && diffWord.MatchString(msg)
}

func isFatal(err error, discussionScoped bool) bool {
	if err == nil {
		return false
	}
	code, _, ok := statusOf(err)
	if !ok {
		return true // network / unknown
	}
	switch code {
	case 401, 403, 429:
		return true
	case 404:
		return !discussionScoped
	default:
		return code >= 500
	}
}
