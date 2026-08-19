package publish

import (
	"fmt"
	"strings"

	gogitlab "gitlab.com/gitlab-org/api/client-go/v2"

	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/report"
)

func discussionPosition(rep *report.Report, f model.Finding) *gogitlab.PositionOptions {
	refs := model.DiffRefs{}
	if rep != nil {
		refs = rep.Refs
	}
	pos := &gogitlab.PositionOptions{
		BaseSHA:      gogitlab.Ptr(refs.BaseSHA),
		StartSHA:     gogitlab.Ptr(refs.StartSHA),
		HeadSHA:      gogitlab.Ptr(refs.HeadSHA),
		NewPath:      gogitlab.Ptr(f.Path),
		OldPath:      gogitlab.Ptr(discussionOldPath(rep, f)),
		PositionType: gogitlab.Ptr("text"),
	}
	switch {
	case f.InlineEligible:
		pos.NewLine = gogitlab.Ptr(int64(f.Line))
	case f.OldLine > 0:
		pos.OldLine = gogitlab.Ptr(int64(f.OldLine))
	}
	return pos
}

func discussionOldPath(rep *report.Report, f model.Finding) string {
	if rep != nil && rep.Change != nil {
		if fc, ok := rep.Change.FileByNewPath(f.Path); ok && fc.OldPath != "" {
			return fc.OldPath
		}
	}
	return f.Path
}

func commitStatusState(rep *report.Report) string {
	if rep != nil && rep.GateFailed {
		return "failed"
	}
	return "success"
}

func commitStatusDescription(rep *report.Report) string {
	n := 0
	if rep != nil {
		n = len(rep.Findings)
	}
	planned, completed := 0, 0
	degraded, incomplete := false, false
	if rep != nil {
		planned, completed = rep.PassesPlanned, rep.PassesCompleted
		degraded, incomplete = rep.Degraded, rep.Incomplete
	}
	desc := fmt.Sprintf("%d findings; %d/%d passes completed", n, completed, planned)
	switch {
	case incomplete && degraded:
		desc = "incomplete+degraded: " + desc
	case incomplete:
		desc = "incomplete: " + desc
	case degraded:
		desc = "degraded: " + desc
	}
	if len(desc) > 255 {
		return desc[:255]
	}
	return desc
}

func appendUnique(notes []string, msg string) []string {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return notes
	}
	for _, n := range notes {
		if n == msg {
			return notes
		}
	}
	return append(notes, msg)
}
