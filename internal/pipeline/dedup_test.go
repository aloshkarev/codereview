package pipeline

import (
	"testing"

	"gitlab.local/tools/codereview/internal/model"
)

func TestDedupDropsLLMIdenticalToAnalyzerFingerprint(t *testing.T) {
	llmF := wipeFinding("off-by-one", 5, wipeL5)
	an := llmF
	an.Origin = model.OriginAnalyzer
	an.Tool = "staticcheck"
	an.Category = "analyzer"
	an.RuleID = "SA4006"
	an.Fingerprint = llmF.Fingerprint
	kept, notes := DedupAgainstAnalyzers([]model.Finding{llmF}, []model.Finding{an}, 2)
	if len(kept) != 0 {
		t.Fatalf("kept = %d, want 0", len(kept))
	}
	if len(notes) == 0 {
		t.Fatal("expected a note naming the dropped fingerprint")
	}
}

func TestDedupKeepsLLMNearAnalyzerWhenItAddsInformation(t *testing.T) {
	t.Run("cwe-only similar titles drop", func(t *testing.T) {
		llmF := wipeFinding("unused-write", 5, wipeL5)
		llmF.Title = "this value of xs is never used"
		llmF.CWE = "CWE-89"
		an := model.Finding{
			Origin:      model.OriginAnalyzer,
			Tool:        "cppcheck",
			Category:    "analyzer",
			RuleID:      "unreadVariable",
			Path:        wipeFile,
			Line:        5,
			Title:       "this value of xs is never used",
			CWE:         "CWE-1",
			Fingerprint: "other",
		}
		kept, _ := DedupAgainstAnalyzers([]model.Finding{llmF}, []model.Finding{an}, 2)
		if len(kept) != 0 {
			t.Fatalf("kept = %d, want 0 (CWE sticker on the same title)", len(kept))
		}
	})
	t.Run("cwe-only different titles keep", func(t *testing.T) {
		llmF := wipeFinding("sql-injection", 5, wipeL5)
		llmF.Title = "sql injection from form value"
		llmF.CWE = "CWE-89"
		an := model.Finding{
			Origin:      model.OriginAnalyzer,
			Tool:        "cppcheck",
			Category:    "analyzer",
			RuleID:      "unreadVariable",
			Path:        wipeFile,
			Line:        5,
			Title:       "this value of xs is never used",
			CWE:         "CWE-1",
			Fingerprint: "other",
		}
		kept, _ := DedupAgainstAnalyzers([]model.Finding{llmF}, []model.Finding{an}, 2)
		if len(kept) != 1 {
			t.Fatalf("kept = %d, want 1 (known CWE and titles fail Jaccard)", len(kept))
		}
	})
	t.Run("spans-only structural source sink keep", func(t *testing.T) {
		llmF := wipeFinding("sql-injection", 5, wipeL5)
		llmF.Category = "security"
		llmF.CWE = ""
		llmF.Evidence = []model.EvidenceSpan{
			{Path: wipeFile, StartLine: 4, EndLine: 4, Snippet: wipeL4},
			{Path: wipeFile, StartLine: 5, EndLine: 5, Snippet: wipeL5},
		}
		an := model.Finding{
			Origin:      model.OriginAnalyzer,
			Tool:        "staticcheck",
			Category:    "analyzer",
			RuleID:      "SA4006",
			Path:        wipeFile,
			Line:        5,
			Title:       "this value of xs is never used",
			Fingerprint: "other",
		}
		kept, _ := DedupAgainstAnalyzers([]model.Finding{llmF}, []model.Finding{an}, 2)
		if len(kept) != 1 {
			t.Fatalf("kept = %d, want 1 (two distinct sites the analyzer did not name)", len(kept))
		}
	})
	t.Run("spans-only same site drop", func(t *testing.T) {
		llmF := wipeFinding("unused-write", 5, wipeL5)
		llmF.Title = "this value of xs is never used"
		llmF.Description = "staticcheck SA4006: value never used"
		llmF.Evidence = []model.EvidenceSpan{
			{Path: wipeFile, StartLine: 5, EndLine: 5, Snippet: wipeL5},
			{Path: wipeFile, StartLine: 5, EndLine: 5, Snippet: wipeL5 + " // echo"},
		}
		an := model.Finding{
			Origin:      model.OriginAnalyzer,
			Tool:        "staticcheck",
			Category:    "analyzer",
			RuleID:      "SA4006",
			Path:        wipeFile,
			Line:        5,
			Title:       "this value of xs is never used",
			Fingerprint: "other",
		}
		kept, _ := DedupAgainstAnalyzers([]model.Finding{llmF}, []model.Finding{an}, 2)
		if len(kept) != 0 {
			t.Fatalf("kept = %d, want 0 (chatty extra span on the same site)", len(kept))
		}
	})
	t.Run("both cwe and structural spans keep", func(t *testing.T) {
		llmF := wipeFinding("sql-injection", 5, wipeL5)
		llmF.Category = "security"
		llmF.Title = "sql injection from form value"
		llmF.CWE = "CWE-89"
		llmF.Evidence = []model.EvidenceSpan{
			{Path: wipeFile, StartLine: 4, EndLine: 4, Snippet: wipeL4},
			{Path: wipeFile, StartLine: 5, EndLine: 5, Snippet: wipeL5},
		}
		an := model.Finding{
			Origin:      model.OriginAnalyzer,
			Tool:        "cppcheck",
			Category:    "analyzer",
			RuleID:      "unreadVariable",
			Path:        wipeFile,
			Line:        5,
			Title:       "this value of xs is never used",
			CWE:         "CWE-1",
			Fingerprint: "other",
		}
		kept, _ := DedupAgainstAnalyzers([]model.Finding{llmF}, []model.Finding{an}, 2)
		if len(kept) != 1 {
			t.Fatalf("kept = %d, want 1 (different CWE with dissimilar titles and structural spans)", len(kept))
		}
	})
}

func TestDedupDropsProximityRestatement(t *testing.T) {
	llmF := wipeFinding("unused-write", 5, wipeL5)
	llmF.Title = "this value of xs is never used"
	llmF.Description = "staticcheck SA4006: value never used"
	an := model.Finding{
		Origin:      model.OriginAnalyzer,
		Tool:        "staticcheck",
		Category:    "analyzer",
		RuleID:      "SA4006",
		Path:        wipeFile,
		Line:        4,
		Title:       "this value of xs is never used",
		Fingerprint: "an-fp",
	}
	kept, notes := DedupAgainstAnalyzers([]model.Finding{llmF}, []model.Finding{an}, 2)
	if len(kept) != 0 {
		t.Fatalf("kept proximity restatement, kept = %d", len(kept))
	}
	if !containsNoteFrag(notes, ReasonDedupProximity) && !containsNoteFrag(notes, llmF.Fingerprint) {
		t.Errorf("notes = %v, want proximity reason or fingerprint", notes)
	}
}

func TestDedupKeepsFarAwayFinding(t *testing.T) {
	llmF := wipeFinding("off-by-one", 5, wipeL5)
	an := model.Finding{
		Origin:   model.OriginAnalyzer,
		Category: "analyzer",
		RuleID:   "SA4006",
		Path:     wipeFile,
		Line:     55,
		Title:    "unused",
	}
	kept, _ := DedupAgainstAnalyzers([]model.Finding{llmF}, []model.Finding{an}, 2)
	if len(kept) != 1 {
		t.Fatalf("kept = %d, want 1 for 50-line gap", len(kept))
	}
}

func TestDedupCollapsesDuplicateLLMFingerprints(t *testing.T) {
	a := wipeFinding("off-by-one", 5, wipeL5)
	b := a
	b.Confidence = 0.91
	b.Evidence = append([]model.EvidenceSpan{}, a.Evidence...)
	b.Evidence = append(b.Evidence, model.EvidenceSpan{Path: wipeFile, StartLine: 4, EndLine: 4, Snippet: wipeL4})
	kept, dropped := DedupLLM([]model.Finding{a, b})
	if len(kept) != 1 {
		t.Fatalf("kept = %d, want 1", len(kept))
	}
	if kept[0].Confidence != 0.91 {
		t.Errorf("confidence = %v, want higher 0.91", kept[0].Confidence)
	}
	if len(kept[0].Evidence) < 2 {
		t.Errorf("evidence not merged: %d", len(kept[0].Evidence))
	}
	if len(dropped) != 1 {
		t.Fatalf("dropped = %d, want 1", len(dropped))
	}
}
