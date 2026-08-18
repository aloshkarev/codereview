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
	ReasonAlwaysCorrectness     = "rule:always-correctness"
	ReasonCommentOnly           = "rule:comment-only"
	ReasonNoConcurrency         = "rule:no-concurrency-signal"
	ReasonConcurrency           = "rule:concurrency-signal"
	ReasonPythonNoMemory        = "rule:python-no-memory"
	ReasonNoMemory              = "rule:no-memory-signal"
	ReasonMemory                = "rule:memory-signal"
	ReasonNoError               = "rule:no-error-signal"
	ReasonErrorSwallow          = "rule:error-swallow"
	ReasonErrorAmbiguous        = "rule:error-present-ambiguous"
	ReasonNoSecurity            = "rule:no-security-signal"
	ReasonSecurity              = "rule:security-sink"
	ReasonNoAPI                 = "rule:no-api-signal"
	ReasonExportedSig           = "rule:exported-signature"
	ReasonExportedBody          = "rule:exported-body-ambiguous"
	ReasonExportedBodyNoCallers = "rule:exported-body-no-callers"
	ReasonNoResource            = "rule:no-resource-signal"
	ReasonResource              = "rule:resource-acquire"
	ReasonNoPerformance         = "rule:no-performance-shape"
	ReasonPerformanceLoop       = "rule:performance-loop"
	ReasonPerformanceBatch      = "rule:performance-batch"
	ReasonPerformanceLockIO     = "rule:performance-lock-io"
	ReasonClassDisabled         = "rule:class-disabled"
	ReasonNotInPasses           = "rule:not-in-passes"
	ReasonPackDisabled          = "rule:pack-disabled"
	ReasonModelSelected         = "model:selected"
	ReasonModelNotSelected      = "model:not-selected"
	ReasonBudgetDropped         = "budget:dropped"
)

type ClassDecision struct {
	Class    rules.RiskClass `json:"class"`
	Status   Status          `json:"status"`
	Reason   string          `json:"reason"`
	Selected bool            `json:"selected"`
}

// RuleInput is the pure-function view of one hunk. No I/O. Tokens are a
// caller-provided parse of the hunk fragment (comments and string literals
// already excluded).
type RuleInput struct {
	Language  model.Language
	Path      string
	Hunk      model.Hunk
	Findings  []model.Finding
	Symbols   []tslang.Symbol
	Tokens    tslang.SourceTokens
	OldTokens tslang.SourceTokens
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

func identSet(tok tslang.SourceTokens, symbols []tslang.Symbol) map[string]struct{} {
	m := make(map[string]struct{}, len(tok.Identifiers)+len(symbols))
	for _, o := range tok.Identifiers {
		m[o.Name] = struct{}{}
	}
	for _, s := range symbols {
		if s.Name != "" {
			m[s.Name] = struct{}{}
		}
	}
	return m
}

func hasIdent(ids map[string]struct{}, names ...string) bool {
	for _, n := range names {
		if _, ok := ids[n]; ok {
			return true
		}
	}
	return false
}

func hasKind(tok tslang.SourceTokens, kinds ...string) bool {
	for _, k := range kinds {
		if tok.HasKind(k) {
			return true
		}
	}
	return false
}

// Evaluate classifies one hunk. Findings never add a class; they are ignored
// here so a linter hit cannot manufacture a pass (T15 would drop restatements).
func Evaluate(in RuleInput) []ClassDecision {
	_ = in.Findings
	ids := identSet(in.Tokens, in.Symbols)
	out := make([]ClassDecision, 0, 8)
	for _, class := range rules.AllRiskClasses() {
		switch class {
		case rules.ClassCorrectness:
			if hasNonCommentChange(in.Language, in.Hunk) {
				out = append(out, selectClass(class, ReasonAlwaysCorrectness))
			} else {
				out = append(out, rejectClass(class, ReasonCommentOnly))
			}
		case rules.ClassConcurrency:
			if concurrencySignal(in.Tokens, ids) {
				out = append(out, selectClass(class, ReasonConcurrency))
			} else {
				out = append(out, rejectClass(class, ReasonNoConcurrency))
			}
		case rules.ClassMemory:
			if in.Language == model.LangPython {
				out = append(out, rejectClass(class, ReasonPythonNoMemory))
				break
			}
			if memorySignal(in.Language, in.Tokens, ids) {
				out = append(out, selectClass(class, ReasonMemory))
			} else {
				out = append(out, rejectClass(class, ReasonNoMemory))
			}
		case rules.ClassErrorHandling:
			out = append(out, decideError(in.Tokens, ids))
		case rules.ClassSecurity:
			if securitySignal(in.Language, in.Tokens, ids) {
				out = append(out, selectClass(class, ReasonSecurity))
			} else {
				out = append(out, rejectClass(class, ReasonNoSecurity))
			}
		case rules.ClassAPIContract:
			out = append(out, decideAPI(in.Language, in.Tokens, in.OldTokens, in.Symbols))
		case rules.ClassResource:
			if resourceSignal(in.Language, ids) {
				out = append(out, selectClass(class, ReasonResource))
			} else {
				out = append(out, rejectClass(class, ReasonNoResource))
			}
		case rules.ClassPerformance:
			out = append(out, decidePerformance(in.Tokens, ids))
		default:
			out = append(out, rejectClass(class, ReasonClassDisabled))
		}
	}
	return out
}

func concurrencySignal(tok tslang.SourceTokens, ids map[string]struct{}) bool {
	if hasKind(tok, "go_statement", "channel_type", "select_statement", "go", "chan") {
		return true
	}
	return hasIdent(ids,
		"Mutex", "RWMutex", "WaitGroup", "Lock", "Unlock", "RLock", "RUnlock",
		"RwLock", "Arc", "Once", "Cond",
		"threading", "asyncio", "multiprocessing", "errgroup",
		"thread", "Thread", "spawn",
		"pthread_mutex_lock", "pthread_mutex_unlock", "pthread_create",
		"pthread_cond_wait", "pthread_rwlock_rdlock", "pthread_rwlock_wrlock",
		"lock_guard", "unique_lock", "shared_mutex",
		"atomic",
	)
}

func memorySignal(lang model.Language, tok tslang.SourceTokens, ids map[string]struct{}) bool {
	switch lang {
	case model.LangGo:
		return hasIdent(ids, "unsafe", "SliceHeader", "StringHeader", "uintptr")
	case model.LangRust:
		if hasKind(tok, "unsafe_block", "unsafe") {
			return true
		}
		if strings.Contains(tok.CodeView, "as *") {
			return true
		}
		return hasIdent(ids, "transmute", "MaybeUninit")
	case model.LangCPP:
		if hasKind(tok, "new_expression", "delete_expression", "new", "delete") {
			return true
		}
		return hasIdent(ids,
			"malloc", "calloc", "realloc", "free", "memcpy", "strcpy", "sprintf",
			"unique_ptr", "shared_ptr", "string_view", "make_unique", "make_shared",
		)
	default:
		return hasIdent(ids, "malloc", "calloc", "realloc", "free", "memcpy", "strcpy", "sprintf")
	}
}

func decideError(tok tslang.SourceTokens, ids map[string]struct{}) ClassDecision {
	if isErrorSwallow(tok, ids) {
		return selectClass(rules.ClassErrorHandling, ReasonErrorSwallow)
	}
	if isErrorPresent(tok, ids) {
		return uncertainClass(rules.ClassErrorHandling, ReasonErrorAmbiguous)
	}
	return rejectClass(rules.ClassErrorHandling, ReasonNoError)
}

func isErrorSwallow(tok tslang.SourceTokens, ids map[string]struct{}) bool {
	if tok.ExceptPass || tok.CatchEmpty {
		return true
	}
	if hasIdent(ids, "unwrap", "expect") {
		return true
	}
	if _, blank := ids["_"]; blank {
		if hasKind(tok, "call_expression", "call") {
			return true
		}
		if _, errIdent := ids["err"]; errIdent {
			return true
		}
	}
	if hasIdent(ids, "panic") && isErrorPresent(tok, ids) {
		return true
	}
	return false
}

func isErrorPresent(tok tslang.SourceTokens, ids map[string]struct{}) bool {
	if hasKind(tok,
		"except_clause", "except", "catch_clause", "catch",
		"try_statement", "try", "raise_statement", "raise",
	) {
		return true
	}
	if hasIdent(ids, "err", "errno", "Result", "error") {
		return true
	}
	return false
}

func securitySignal(lang model.Language, tok tslang.SourceTokens, ids map[string]struct{}) bool {
	if hasIdent(ids, "eval", "pickle", "subprocess", "InsecureSkipVerify") {
		return true
	}
	if hasIdent(ids, "system") {
		return true
	}
	if _, yaml := ids["yaml"]; yaml {
		if _, load := ids["load"]; load {
			return true
		}
	}
	if _, execIdent := ids["exec"]; execIdent {
		if lang == model.LangPython || hasIdent(ids, "Command") {
			return true
		}
	}
	if _, q := ids["Query"]; q && strings.Contains(tok.CodeView, "+") {
		return true
	}
	if hasIdent(ids, "api_key", "password", "secret", "Password", "Secret") {
		return true
	}
	return false
}

func decideAPI(mlang model.Language, neu, old tslang.SourceTokens, symbols []tslang.Symbol) ClassDecision {
	if hasExportedSignature(mlang, neu) || hasExportedSignature(mlang, old) {
		return selectClass(rules.ClassAPIContract, ReasonExportedSig)
	}
	if exportedBodyChange(mlang, neu, symbols) {
		return uncertainClass(rules.ClassAPIContract, ReasonExportedBody)
	}
	return rejectClass(rules.ClassAPIContract, ReasonNoAPI)
}

func hasExportedSignature(lang model.Language, tok tslang.SourceTokens) bool {
	for _, tag := range tok.FieldTags {
		if strings.Contains(tag, "json:") || strings.Contains(tag, "yaml:") {
			return true
		}
	}
	switch lang {
	case model.LangGo:
		for _, name := range append(append([]string{}, tok.FuncNames...), tok.TypeNames...) {
			if exportedIdent(name) {
				return true
			}
		}
	case model.LangRust:
		return tok.HasPub
	case model.LangPython:
		return pythonAPISignal(tok)
	case model.LangC, model.LangCPP:
		for _, name := range tok.TypeNames {
			if name != "" && !strings.HasPrefix(name, "_") {
				return true
			}
		}
		if tok.NonStaticFunc {
			return true
		}
		if lang == model.LangCPP && hasKind(tok, "virtual", "virtual_specifier", "override") {
			return true
		}
	}
	return false
}

func pythonAPISignal(tok tslang.SourceTokens) bool {
	for _, name := range tok.TypeNames {
		if name != "" && !strings.HasPrefix(name, "_") {
			return true
		}
	}
	return pythonPublicDecorator(tok.Decorators)
}

func pythonPublicDecorator(ds []string) bool {
	surface := map[string]struct{}{
		"route": {}, "endpoint": {}, "api_view": {},
	}
	http := map[string]struct{}{
		"get": {}, "post": {}, "put": {}, "patch": {}, "delete": {}, "websocket": {},
	}
	host := map[string]struct{}{
		"app": {}, "api": {}, "router": {}, "blueprint": {},
	}
	hasHost, hasHTTP := false, false
	for _, d := range ds {
		if _, ok := surface[d]; ok {
			return true
		}
		if _, ok := http[d]; ok {
			hasHTTP = true
		}
		if _, ok := host[d]; ok {
			hasHost = true
		}
	}
	return hasHost && hasHTTP
}

func exportedIdent(s string) bool {
	if s == "" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(s)
	return unicode.IsUpper(r)
}

func exportedBodyChange(mlang model.Language, neu tslang.SourceTokens, symbols []tslang.Symbol) bool {
	if len(symbols) == 0 {
		return false
	}
	if hasExportedSignature(mlang, neu) {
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

func resourceSignal(lang model.Language, ids map[string]struct{}) bool {
	if hasIdent(ids, "socket") {
		return true
	}
	if hasIdent(ids, "NewTicker") {
		return true
	}
	if lang == model.LangPython && hasIdent(ids, "open") {
		return true
	}
	if hasIdent(ids, "os") && hasIdent(ids, "Open", "Create", "OpenFile") {
		return true
	}
	if hasIdent(ids, "net") && hasIdent(ids, "Listen", "Dial") {
		return true
	}
	if hasIdent(ids, "sql") && hasIdent(ids, "Open") {
		return true
	}
	return false
}

func decidePerformance(tok tslang.SourceTokens, ids map[string]struct{}) ClassDecision {
	if hasIdent(ids, "HandlePacket", "ProcessBatch", "packet", "batch") {
		return selectClass(rules.ClassPerformance, ReasonPerformanceBatch)
	}
	if lockIO(ids) {
		return selectClass(rules.ClassPerformance, ReasonPerformanceLockIO)
	}
	if hasKind(tok,
		"for_statement", "while_statement", "do_statement",
		"for_expression", "while_expression", "loop_expression",
		"for", "while", "loop",
	) {
		return selectClass(rules.ClassPerformance, ReasonPerformanceLoop)
	}
	return rejectClass(rules.ClassPerformance, ReasonNoPerformance)
}

func lockIO(ids map[string]struct{}) bool {
	lock := hasIdent(ids,
		"Lock", "Unlock", "RLock", "RUnlock", "Mutex", "RWMutex",
		"lock_guard", "pthread_mutex_lock", "pthread_mutex_unlock",
	)
	if !lock {
		return false
	}
	return hasIdent(ids, "http", "ReadFile", "WriteFile", "Query") ||
		(hasIdent(ids, "sql") && hasIdent(ids, "Query", "Exec"))
}

func hasNonCommentChange(lang model.Language, h model.Hunk) bool {
	for _, ln := range h.Lines {
		if ln.Kind == model.LineContext {
			continue
		}
		if isFullLineComment(lang, ln.Text) {
			continue
		}
		if strings.TrimSpace(ln.Text) == "" {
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
	if strings.HasPrefix(s, "//") {
		return true
	}
	if !strings.HasPrefix(s, "/*") {
		return false
	}
	rest := s[2:]
	i := strings.Index(rest, "*/")
	if i < 0 {
		return true
	}
	return strings.TrimSpace(rest[i+2:]) == ""
}
