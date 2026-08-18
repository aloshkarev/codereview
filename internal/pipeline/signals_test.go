package pipeline

import (
	"testing"

	"gitlab.local/tools/codereview/internal/lang"
	"gitlab.local/tools/codereview/internal/model"
	"gitlab.local/tools/codereview/internal/rules"
)

func addedHunk(lines ...string) model.Hunk {
	h := model.Hunk{NewStart: 1, NewCount: len(lines)}
	for i, s := range lines {
		h.Lines = append(h.Lines, model.Line{
			Kind:    model.LineAdded,
			NewLine: i + 1,
			Text:    s,
		})
	}
	return h
}

func eval(lang model.Language, lines ...string) []ClassDecision {
	return Evaluate(RuleInput{
		Language: lang,
		Path:     "file" + ext(lang),
		Hunk:     addedHunk(lines...),
	})
}

func ext(lang model.Language) string {
	switch lang {
	case model.LangC:
		return ".c"
	case model.LangCPP:
		return ".cpp"
	case model.LangRust:
		return ".rs"
	case model.LangPython:
		return ".py"
	default:
		return ".go"
	}
}

func mustDecision(t *testing.T, ds []ClassDecision, class rules.RiskClass) ClassDecision {
	t.Helper()
	for _, d := range ds {
		if d.Class == class {
			return d
		}
	}
	t.Fatalf("missing class %s in %#v", class, ds)
	return ClassDecision{}
}

func assertClass(t *testing.T, ds []ClassDecision, class rules.RiskClass, status Status, reason string) {
	t.Helper()
	d := mustDecision(t, ds, class)
	if d.Status != status {
		t.Errorf("%s status = %q, want %q (reason %q)", class, d.Status, status, d.Reason)
	}
	if d.Reason != reason {
		t.Errorf("%s reason = %q, want %q", class, d.Reason, reason)
	}
	wantSelected := status == StatusSelect
	if d.Selected != wantSelected {
		t.Errorf("%s Selected = %v, want %v", class, d.Selected, wantSelected)
	}
}

func TestEvaluateReturnsAllClassesInTaxonomyOrder(t *testing.T) {
	ds := eval(model.LangGo, "x := 1")
	want := rules.AllRiskClasses()
	if len(ds) != len(want) {
		t.Fatalf("len = %d, want %d", len(ds), len(want))
	}
	for i, c := range want {
		if ds[i].Class != c {
			t.Errorf("Decisions[%d] = %s, want %s", i, ds[i].Class, c)
		}
	}
}

func TestCorrectnessAlwaysSelectedOnCodeChange(t *testing.T) {
	for _, lang := range []model.Language{model.LangGo, model.LangPython, model.LangC, model.LangCPP, model.LangRust} {
		ds := eval(lang, "x := 1")
		assertClass(t, ds, rules.ClassCorrectness, StatusSelect, ReasonAlwaysCorrectness)
	}
}

func TestConcurrencyFiresOnGoSyncAndNotOnPlainAssignment(t *testing.T) {
	assertClass(t, eval(model.LangGo, "mu.Lock()", "shared++", "mu.Unlock()"),
		rules.ClassConcurrency, StatusSelect, ReasonConcurrency)
	assertClass(t, eval(model.LangGo, "ch := make(chan int)", "go worker(ch)"),
		rules.ClassConcurrency, StatusSelect, ReasonConcurrency)
	assertClass(t, eval(model.LangGo, "x := 1", "y := x+1"),
		rules.ClassConcurrency, StatusReject, ReasonNoConcurrency)
}

func TestConcurrencyFiresPerLanguageAndIgnoresComments(t *testing.T) {
	assertClass(t, eval(model.LangRust, "let m = Mutex::new(0);", "std::thread::spawn(|| {});"),
		rules.ClassConcurrency, StatusSelect, ReasonConcurrency)
	assertClass(t, eval(model.LangC, "pthread_mutex_lock(&m);", "counter++;"),
		rules.ClassConcurrency, StatusSelect, ReasonConcurrency)
	assertClass(t, eval(model.LangCPP, "std::thread t(worker);", "t.join();"),
		rules.ClassConcurrency, StatusSelect, ReasonConcurrency)
	assertClass(t, eval(model.LangPython, "t = threading.Thread(target=run)", "t.start()"),
		rules.ClassConcurrency, StatusSelect, ReasonConcurrency)
	assertClass(t, eval(model.LangGo, "// mu.Lock()", "x := 1"),
		rules.ClassConcurrency, StatusReject, ReasonNoConcurrency)
}

func TestPythonNeverSelectsMemory(t *testing.T) {
	ds := eval(model.LangPython, "buf = bytearray(256)", "n = ctypes.c_int()")
	assertClass(t, ds, rules.ClassMemory, StatusReject, ReasonPythonNoMemory)
}

func TestMemoryFiresOnCAndNotOnPlainAssignment(t *testing.T) {
	assertClass(t, eval(model.LangC, "p = malloc(n);", "memcpy(p, src, n);"),
		rules.ClassMemory, StatusSelect, ReasonMemory)
	assertClass(t, eval(model.LangC, "int x = 1;"),
		rules.ClassMemory, StatusReject, ReasonNoMemory)
	assertClass(t, eval(model.LangCPP, "auto *p = new Widget();", "delete p;"),
		rules.ClassMemory, StatusSelect, ReasonMemory)
	assertClass(t, eval(model.LangRust, "unsafe { *p = 1; }"),
		rules.ClassMemory, StatusSelect, ReasonMemory)
	assertClass(t, eval(model.LangGo, "p := unsafe.Pointer(x)"),
		rules.ClassMemory, StatusSelect, ReasonMemory)
	assertClass(t, eval(model.LangGo, "x := 1"),
		rules.ClassMemory, StatusReject, ReasonNoMemory)
}

func TestNewDeleteSelectsMemoryNotResource(t *testing.T) {
	ds := eval(model.LangCPP, "auto *p = new Widget();", "delete p;")
	assertClass(t, ds, rules.ClassMemory, StatusSelect, ReasonMemory)
	assertClass(t, ds, rules.ClassResource, StatusReject, ReasonNoResource)
}

func TestGoroutineSelectsConcurrencyNotResource(t *testing.T) {
	ds := eval(model.LangGo, "go worker()")
	assertClass(t, ds, rules.ClassConcurrency, StatusSelect, ReasonConcurrency)
	assertClass(t, ds, rules.ClassResource, StatusReject, ReasonNoResource)
}

func TestErrorSwallowSelectsAndAbsenceRejects(t *testing.T) {
	assertClass(t, eval(model.LangGo, "_ = f.Close()"),
		rules.ClassErrorHandling, StatusSelect, ReasonErrorSwallow)
	assertClass(t, eval(model.LangPython, "try:", "    f()", "except:", "    pass"),
		rules.ClassErrorHandling, StatusSelect, ReasonErrorSwallow)
	assertClass(t, eval(model.LangRust, "let v = x.unwrap();"),
		rules.ClassErrorHandling, StatusSelect, ReasonErrorSwallow)
	assertClass(t, eval(model.LangGo, "x := 1"),
		rules.ClassErrorHandling, StatusReject, ReasonNoError)
}

func TestErrorHandlingAmbiguousWhenPresentButNotSwallowed(t *testing.T) {
	ds := eval(model.LangGo, "if err != nil {", "    return err", "}")
	assertClass(t, ds, rules.ClassErrorHandling, StatusUncertain, ReasonErrorAmbiguous)
}

func TestSecurityFiresOnSinkAndNotOnPlainAssignment(t *testing.T) {
	assertClass(t, eval(model.LangPython, "eval(user_input)"),
		rules.ClassSecurity, StatusSelect, ReasonSecurity)
	assertClass(t, eval(model.LangGo, "http.DefaultTransport = &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}"),
		rules.ClassSecurity, StatusSelect, ReasonSecurity)
	assertClass(t, eval(model.LangGo, "x := 1"),
		rules.ClassSecurity, StatusReject, ReasonNoSecurity)
}

func TestAPIContractFiresOnExportedSignature(t *testing.T) {
	assertClass(t, eval(model.LangGo, "func Public(a int) error {", "    return nil", "}"),
		rules.ClassAPIContract, StatusSelect, ReasonExportedSig)
	assertClass(t, eval(model.LangGo, "func hidden(a int) {", "    return", "}"),
		rules.ClassAPIContract, StatusReject, ReasonNoAPI)
	assertClass(t, eval(model.LangRust, "pub fn open_session(id: u64) -> Result<()> {", "    Ok(())", "}"),
		rules.ClassAPIContract, StatusSelect, ReasonExportedSig)
}

func TestAPIContractUncertainOnExportedBodyWithCallers(t *testing.T) {
	h := addedHunk("    return x + 1")
	syms := []lang.Symbol{{
		Name:      "Public",
		Kind:      lang.SymbolFunction,
		Path:      "api.go",
		StartLine: 1,
		EndLine:   1,
		Signature: "func Public() int",
	}}
	ds := Evaluate(RuleInput{
		Language: model.LangGo,
		Path:     "api.go",
		Hunk:     h,
		Symbols:  syms,
	})
	assertClass(t, ds, rules.ClassAPIContract, StatusUncertain, ReasonExportedBody)
}

func TestResourceFiresOnHandleAcquire(t *testing.T) {
	assertClass(t, eval(model.LangGo, `f, err := os.Open(path)`),
		rules.ClassResource, StatusSelect, ReasonResource)
	assertClass(t, eval(model.LangPython, "f = open(path)"),
		rules.ClassResource, StatusSelect, ReasonResource)
	assertClass(t, eval(model.LangGo, "x := 1"),
		rules.ClassResource, StatusReject, ReasonNoResource)
}

func TestPerformanceSelectedOnlyOnNamedShapes(t *testing.T) {
	assertClass(t, eval(model.LangGo, "for i := 0; i < n; i++ {", "    s += i", "}"),
		rules.ClassPerformance, StatusSelect, ReasonPerformanceLoop)
	assertClass(t, eval(model.LangGo, "func HandlePacket(p Packet) {", "    decode(p)", "}"),
		rules.ClassPerformance, StatusSelect, ReasonPerformanceBatch)
	assertClass(t, eval(model.LangGo, "mu.Lock()", `http.Get(url)`, "mu.Unlock()"),
		rules.ClassPerformance, StatusSelect, ReasonPerformanceLockIO)
	assertClass(t, eval(model.LangGo, "x := 1"),
		rules.ClassPerformance, StatusReject, ReasonNoPerformance)
	assertClass(t, eval(model.LangPython, "value = 1"),
		rules.ClassPerformance, StatusReject, ReasonNoPerformance)
}

func TestLinterFindingsDoNotAddClasses(t *testing.T) {
	h := addedHunk("x := 1")
	findings := []model.Finding{{
		RuleID:   "SA4006",
		Category: "analyzer",
		Path:     "clean.go",
		Line:     1,
		Title:    "this value of err is never used",
		Origin:   model.OriginAnalyzer,
	}}
	ds := Evaluate(RuleInput{
		Language: model.LangGo,
		Path:     "clean.go",
		Hunk:     h,
		Findings: findings,
	})
	assertClass(t, ds, rules.ClassErrorHandling, StatusReject, ReasonNoError)
	assertClass(t, ds, rules.ClassCorrectness, StatusSelect, ReasonAlwaysCorrectness)
	assertClass(t, ds, rules.ClassConcurrency, StatusReject, ReasonNoConcurrency)
}
