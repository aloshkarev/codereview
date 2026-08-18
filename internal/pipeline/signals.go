package pipeline

import (
	"strings"
	"unicode"
	"unicode/utf8"

	tslang "gitlab.local/tools/codereview/internal/lang"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/rules"
)

type Status string

const (
	StatusSelect    Status = "select"
	StatusReject    Status = "reject"
	StatusUncertain Status = "uncertain"
)

const (
	ReasonAlwaysCorrectness = "rule:always-correctness"
	ReasonNoConcurrency     = "rule:no-concurrency-signal"
	ReasonConcurrency       = "rule:concurrency-signal"
	ReasonPythonNoMemory    = "rule:python-no-memory"
	ReasonNoMemory          = "rule:no-memory-signal"
	ReasonMemory            = "rule:memory-signal"
	ReasonNoError           = "rule:no-error-signal"
	ReasonErrorSwallow      = "rule:error-swallow"
	ReasonErrorAmbiguous    = "rule:error-present-ambiguous"
	ReasonNoSecurity        = "rule:no-security-signal"
	ReasonSecurity          = "rule:security-sink"
	ReasonNoAPI             = "rule:no-api-signal"
	ReasonExportedSig       = "rule:exported-signature"
	ReasonExportedBody      = "rule:exported-body-ambiguous"
	ReasonNoResource        = "rule:no-resource-signal"
	ReasonResource          = "rule:resource-acquire"
	ReasonNoPerformance     = "rule:no-performance-shape"
	ReasonPerformanceLoop   = "rule:performance-loop"
	ReasonPerformanceBatch  = "rule:performance-batch"
	ReasonPerformanceLockIO = "rule:performance-lock-io"
	ReasonClassDisabled     = "rule:class-disabled"
	ReasonNotInPasses       = "rule:not-in-passes"
	ReasonPackDisabled      = "rule:pack-disabled"
	ReasonModelSelected     = "model:selected"
	ReasonModelNotSelected  = "model:not-selected"
	ReasonBudgetDropped     = "budget:dropped"
)

type ClassDecision struct {
	Class    rules.RiskClass `json:"class"`
	Status   Status          `json:"status"`
	Reason   string          `json:"reason"`
	Selected bool            `json:"selected"`
}

// RuleInput is the pure-function view of one hunk. No I/O.
type RuleInput struct {
	Language model.Language
	Path     string
	Hunk     model.Hunk
	Findings []model.Finding
	Symbols  []tslang.Symbol
}

func selectClass(c rules.RiskClass, reason string) ClassDecision {
	return ClassDecision{Class: c, Status: StatusSelect, Reason: reason, Selected: true}
}

func rejectClass(c rules.RiskClass, reason string) ClassDecision {
	return ClassDecision{Class: c, Status: StatusReject, Reason: reason, Selected: false}
}

func uncertainClass(c rules.RiskClass, reason string) ClassDecision {
	return ClassDecision{Class: c, Status: StatusUncertain, Reason: reason, Selected: false}
}

// Evaluate classifies one hunk. Findings never add a class; they are ignored
// here so a linter hit cannot manufacture a pass (T15 would drop restatements).
func Evaluate(in RuleInput) []ClassDecision {
	_ = in.Findings
	newLines := viewLines(in.Language, in.Hunk, false)
	allLines := viewLines(in.Language, in.Hunk, true)
	out := make([]ClassDecision, 0, 8)
	for _, class := range rules.AllRiskClasses() {
		switch class {
		case rules.ClassCorrectness:
			if hasNonCommentChange(in.Language, in.Hunk) {
				out = append(out, selectClass(class, ReasonAlwaysCorrectness))
			} else {
				out = append(out, rejectClass(class, ReasonAlwaysCorrectness))
			}
		case rules.ClassConcurrency:
			if containsAny(newLines, concurrencyNeedles) {
				out = append(out, selectClass(class, ReasonConcurrency))
			} else {
				out = append(out, rejectClass(class, ReasonNoConcurrency))
			}
		case rules.ClassMemory:
			if in.Language == model.LangPython {
				out = append(out, rejectClass(class, ReasonPythonNoMemory))
				break
			}
			if containsAny(newLines, memoryNeedles(in.Language)) {
				out = append(out, selectClass(class, ReasonMemory))
			} else {
				out = append(out, rejectClass(class, ReasonNoMemory))
			}
		case rules.ClassErrorHandling:
			out = append(out, decideError(newLines))
		case rules.ClassSecurity:
			if containsAny(newLines, securityNeedles) {
				out = append(out, selectClass(class, ReasonSecurity))
			} else {
				out = append(out, rejectClass(class, ReasonNoSecurity))
			}
		case rules.ClassAPIContract:
			out = append(out, decideAPI(in.Language, allLines, newLines, in.Symbols))
		case rules.ClassResource:
			if containsAny(newLines, resourceNeedles) {
				out = append(out, selectClass(class, ReasonResource))
			} else {
				out = append(out, rejectClass(class, ReasonNoResource))
			}
		case rules.ClassPerformance:
			out = append(out, decidePerformance(newLines))
		default:
			out = append(out, rejectClass(class, ReasonClassDisabled))
		}
	}
	return out
}

func decideError(lines []string) ClassDecision {
	blob := strings.Join(lines, "\n")
	if isErrorSwallow(lines, blob) {
		return selectClass(rules.ClassErrorHandling, ReasonErrorSwallow)
	}
	if isErrorPresent(lines, blob) {
		return uncertainClass(rules.ClassErrorHandling, ReasonErrorAmbiguous)
	}
	return rejectClass(rules.ClassErrorHandling, ReasonNoError)
}

func isErrorSwallow(lines []string, blob string) bool {
	if strings.Contains(blob, "_ = ") || strings.Contains(blob, "_= ") {
		return true
	}
	if strings.Contains(blob, ".unwrap()") || strings.Contains(blob, ".expect(") {
		return true
	}
	if strings.Contains(blob, "panic(") {
		return true
	}
	hasExcept := false
	hasPass := false
	for _, ln := range lines {
		s := strings.TrimSpace(ln)
		if strings.HasPrefix(s, "except") {
			hasExcept = true
		}
		if s == "pass" || strings.HasPrefix(s, "pass ") {
			hasPass = true
		}
		if strings.Contains(s, "catch") && (strings.Contains(s, "{}") || strings.HasSuffix(s, "{")) {
			if strings.Contains(blob, "catch") && strings.Contains(blob, "{}") {
				return true
			}
		}
	}
	return hasExcept && hasPass
}

func isErrorPresent(lines []string, blob string) bool {
	needles := []string{
		"err != nil", "if err", ", err :=", ", err =", "err error",
		"Result<", "except", "catch (", "catch(", "errno", "try:", "raise ",
	}
	return containsAny(lines, needles) || strings.Contains(blob, "Result<")
}

func decideAPI(mlang model.Language, all, neu []string, symbols []tslang.Symbol) ClassDecision {
	if hasExportedSignature(mlang, all) {
		return selectClass(rules.ClassAPIContract, ReasonExportedSig)
	}
	if exportedBodyChange(mlang, neu, symbols) {
		return uncertainClass(rules.ClassAPIContract, ReasonExportedBody)
	}
	return rejectClass(rules.ClassAPIContract, ReasonNoAPI)
}

func hasExportedSignature(lang model.Language, lines []string) bool {
	for _, ln := range lines {
		s := strings.TrimSpace(ln)
		switch lang {
		case model.LangGo:
			if goExportedSig(s) {
				return true
			}
		case model.LangRust:
			if strings.HasPrefix(s, "pub fn ") || strings.HasPrefix(s, "pub struct ") ||
				strings.HasPrefix(s, "pub enum ") || strings.HasPrefix(s, "pub type ") {
				return true
			}
		case model.LangPython:
			if strings.HasPrefix(s, "def ") {
				name := strings.TrimSpace(strings.TrimPrefix(s, "def "))
				if name != "" && !strings.HasPrefix(name, "_") {
					r, _ := utf8.DecodeRuneInString(name)
					if unicode.IsLetter(r) {
						return true
					}
				}
			}
		}
		if strings.Contains(s, "`json:") || strings.Contains(s, "`yaml:") {
			return true
		}
	}
	return false
}

func goExportedSig(s string) bool {
	if strings.HasPrefix(s, "func ") {
		rest := strings.TrimSpace(strings.TrimPrefix(s, "func "))
		if strings.HasPrefix(rest, "(") {
			idx := strings.Index(rest, ")")
			if idx < 0 {
				return false
			}
			rest = strings.TrimSpace(rest[idx+1:])
		}
		return exportedIdent(rest)
	}
	if strings.HasPrefix(s, "type ") {
		return exportedIdent(strings.TrimSpace(strings.TrimPrefix(s, "type ")))
	}
	return false
}

func exportedIdent(s string) bool {
	if s == "" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(s)
	return unicode.IsUpper(r)
}

func exportedBodyChange(mlang model.Language, newLines []string, symbols []tslang.Symbol) bool {
	if len(symbols) == 0 {
		return false
	}
	if hasExportedSignature(mlang, newLines) {
		return false
	}
	for _, s := range symbols {
		if s.Kind != tslang.SymbolFunction && s.Kind != tslang.SymbolMethod && s.Kind != tslang.SymbolType {
			continue
		}
		if !symbolExported(mlang, s) {
			continue
		}
		return true
	}
	return false
}

func symbolExported(mlang model.Language, s tslang.Symbol) bool {
	switch mlang {
	case model.LangRust:
		return strings.Contains(s.Signature, "pub ") || strings.HasPrefix(s.Signature, "pub")
	case model.LangPython:
		return s.Name != "" && !strings.HasPrefix(s.Name, "_")
	default:
		return exportedIdent(s.Name)
	}
}

func decidePerformance(lines []string) ClassDecision {
	batch := false
	loop := false
	lock := containsAny(lines, lockNeedles)
	io := containsAny(lines, ioNeedles)
	for _, ln := range lines {
		l := strings.ToLower(ln)
		if strings.Contains(l, "handlepacket") || strings.Contains(l, "processbatch") ||
			strings.Contains(l, "packet") || strings.Contains(l, "batch") {
			batch = true
		}
		if strings.HasPrefix(strings.TrimSpace(ln), "for ") || strings.Contains(ln, " for ") ||
			strings.Contains(ln, "while ") || strings.Contains(ln, "loop {") {
			loop = true
		}
	}
	if batch {
		return selectClass(rules.ClassPerformance, ReasonPerformanceBatch)
	}
	if lock && io {
		return selectClass(rules.ClassPerformance, ReasonPerformanceLockIO)
	}
	if loop {
		return selectClass(rules.ClassPerformance, ReasonPerformanceLoop)
	}
	return rejectClass(rules.ClassPerformance, ReasonNoPerformance)
}

var concurrencyNeedles = []string{
	"Mutex", "RWMutex", "WaitGroup", "sync.", "atomic.", "make(chan", "chan ",
	"go ", "pthread_", "std::thread", "std::mutex", "std::async", "thread::spawn",
	"Arc<", "RwLock", "Mutex::", "threading", "asyncio", "multiprocessing",
	"concurrent.futures", "errgroup", "RLock()", "Lock()", "Unlock()", "spawn(",
}

func memoryNeedles(lang model.Language) []string {
	switch lang {
	case model.LangGo:
		return []string{"unsafe.", "SliceHeader", "StringHeader", "uintptr("}
	case model.LangRust:
		return []string{"unsafe", "transmute", "as *", "MaybeUninit"}
	case model.LangCPP:
		return []string{
			"malloc", "calloc", "realloc", "free(", "memcpy", "strcpy",
			"new ", "delete ", "unique_ptr", "shared_ptr", "string_view",
			"make_unique", "make_shared",
		}
	default:
		return []string{"malloc", "calloc", "realloc", "free(", "memcpy", "strcpy", "sprintf"}
	}
}

var securityNeedles = []string{
	"eval(", "exec(", "pickle", "yaml.load", "subprocess", "os.system",
	"InsecureSkipVerify", "os.system", "system(", "api_key", "password =",
	"secret =", "Password =",
}

var resourceNeedles = []string{
	"os.Open", "os.Create", "os.OpenFile", "net.Listen", "net.Dial",
	"sql.Open", "time.NewTicker", "socket(", "open(",
}

var lockNeedles = []string{
	"Lock()", "Unlock()", "Mutex", "lock_guard", "pthread_mutex", "RLock()",
}

var ioNeedles = []string{
	"http.Get", "http.Post", "http.Do", "ReadFile", "WriteFile",
	"os.Read", "os.Write", ".Read(", ".Write(", "Query(", "sql.",
}

func containsAny(lines []string, needles []string) bool {
	for _, ln := range lines {
		for _, n := range needles {
			if n == "go " {
				if goStmt(ln) {
					return true
				}
				continue
			}
			if n == "open(" {
				continue
			}
			if strings.Contains(ln, n) {
				return true
			}
		}
	}
	for _, n := range needles {
		if n == "open(" && pythonOpen(lines) {
			return true
		}
	}
	return false
}

func goStmt(ln string) bool {
	s := strings.TrimSpace(ln)
	if strings.HasPrefix(s, "go ") {
		return true
	}
	return strings.Contains(ln, " go ")
}

func pythonOpen(lines []string) bool {
	for _, ln := range lines {
		if strings.Contains(ln, "fopen") {
			continue
		}
		if strings.Contains(ln, "os.Open") {
			continue
		}
		s := strings.TrimSpace(ln)
		if strings.Contains(s, "open(") {
			return true
		}
	}
	return false
}

func viewLines(lang model.Language, h model.Hunk, includeRemoved bool) []string {
	var out []string
	for _, ln := range h.Lines {
		if !includeRemoved && ln.Kind == model.LineRemoved {
			continue
		}
		if isFullLineComment(lang, ln.Text) {
			continue
		}
		stripped := stripTrailingComment(lang, ln.Text)
		if strings.TrimSpace(stripped) == "" {
			continue
		}
		out = append(out, stripped)
	}
	return out
}

func hasNonCommentChange(lang model.Language, h model.Hunk) bool {
	for _, ln := range h.Lines {
		if ln.Kind == model.LineContext {
			continue
		}
		if isFullLineComment(lang, ln.Text) {
			continue
		}
		if strings.TrimSpace(stripTrailingComment(lang, ln.Text)) == "" {
			continue
		}
		return true
	}
	return false
}

func isFullLineComment(lang model.Language, text string) bool {
	s := strings.TrimSpace(text)
	if s == "" {
		return false
	}
	if lang == model.LangPython {
		return strings.HasPrefix(s, "#")
	}
	if strings.HasPrefix(s, "//") || strings.HasPrefix(s, "/*") {
		return true
	}
	if strings.HasPrefix(s, "* ") || strings.HasPrefix(s, "*/") {
		return true
	}
	return false
}

func stripTrailingComment(lang model.Language, text string) string {
	if lang == model.LangPython {
		if i := strings.Index(text, "#"); i >= 0 {
			return text[:i]
		}
		return text
	}
	if i := strings.Index(text, "//"); i >= 0 {
		return text[:i]
	}
	return text
}
