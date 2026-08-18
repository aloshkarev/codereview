package gitdiff

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"gitlab.local/tools/codereview/internal/model"
)

func fixturePath(t *testing.T, name string) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "test", "testdata", "diffs", name)
}

func parseFixture(t *testing.T, name string) []model.FileChange {
	t.Helper()
	f, err := os.Open(fixturePath(t, name))
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	defer f.Close()
	files, err := ParseUnified(f)
	if err != nil {
		t.Fatalf("ParseUnified(%s): %v", name, err)
	}
	return files
}

func TestParseSimpleGo(t *testing.T) {
	files := parseFixture(t, "simple_go.diff")
	if len(files) != 1 {
		t.Fatalf("files = %d, want 1", len(files))
	}
	fc := files[0]
	if fc.OldPath != "hello.go" || fc.NewPath != "hello.go" {
		t.Errorf("paths = %q -> %q, want hello.go -> hello.go", fc.OldPath, fc.NewPath)
	}
	if fc.Kind != model.ChangeModified {
		t.Errorf("Kind = %q, want %q", fc.Kind, model.ChangeModified)
	}
	if fc.Language != model.LangGo {
		t.Errorf("Language = %q, want %q", fc.Language, model.LangGo)
	}
	if fc.Binary {
		t.Error("Binary = true, want false")
	}
	if len(fc.Hunks) != 1 {
		t.Fatalf("hunks = %d, want 1", len(fc.Hunks))
	}
	h := fc.Hunks[0]
	if h.Header != "@@ -1,5 +1,5 @@" {
		t.Errorf("Header = %q", h.Header)
	}
	if h.OldStart != 1 || h.OldCount != 5 || h.NewStart != 1 || h.NewCount != 5 {
		t.Errorf("hunk range = -%d,%d +%d,%d", h.OldStart, h.OldCount, h.NewStart, h.NewCount)
	}
	want := []model.Line{
		{Kind: model.LineContext, OldLine: 1, NewLine: 1, Text: "package hello"},
		{Kind: model.LineContext, OldLine: 2, NewLine: 2, Text: ""},
		{Kind: model.LineContext, OldLine: 3, NewLine: 3, Text: "func Hello() string {"},
		{Kind: model.LineRemoved, OldLine: 4, NewLine: 0, Text: "\treturn \"hello\""},
		{Kind: model.LineAdded, OldLine: 0, NewLine: 4, Text: "\treturn \"hello, world\""},
		{Kind: model.LineContext, OldLine: 5, NewLine: 5, Text: "}"},
	}
	if !slices.Equal(h.Lines, want) {
		t.Errorf("Lines mismatch\ngot:\n%s\nwant:\n%s", formatLines(h.Lines), formatLines(want))
	}
}

func TestParseMultiLang(t *testing.T) {
	files := parseFixture(t, "multi_lang.diff")
	if len(files) != 3 {
		t.Fatalf("files = %d, want 3", len(files))
	}
	cases := []struct {
		old, new string
		kind     model.ChangeKind
		lang     model.Language
		hunks    int
	}{
		{"src/foo.c", "src/foo.c", model.ChangeModified, model.LangC, 2},
		{"src/bar.rs", "src/bar.rs", model.ChangeModified, model.LangRust, 2},
		{"src/baz.py", "src/baz.py", model.ChangeModified, model.LangPython, 2},
	}
	for i, tc := range cases {
		fc := files[i]
		if fc.OldPath != tc.old || fc.NewPath != tc.new {
			t.Errorf("file %d paths = %q -> %q, want %q -> %q", i, fc.OldPath, fc.NewPath, tc.old, tc.new)
		}
		if fc.Kind != tc.kind {
			t.Errorf("file %d Kind = %q, want %q", i, fc.Kind, tc.kind)
		}
		if fc.Language != tc.lang {
			t.Errorf("file %d Language = %q, want %q", i, fc.Language, tc.lang)
		}
		if len(fc.Hunks) != tc.hunks {
			t.Errorf("file %d hunks = %d, want %d", i, len(fc.Hunks), tc.hunks)
		}
	}
	h := files[0].Hunks[1]
	if h.Header != "@@ -20,3 +21,4 @@ int helper(void) {" {
		t.Errorf("foo.c second hunk header = %q", h.Header)
	}
	if h.OldStart != 20 || h.OldCount != 3 || h.NewStart != 21 || h.NewCount != 4 {
		t.Errorf("foo.c second hunk range = -%d,%d +%d,%d", h.OldStart, h.OldCount, h.NewStart, h.NewCount)
	}
}

func TestParseRename(t *testing.T) {
	files := parseFixture(t, "rename.diff")
	if len(files) != 1 {
		t.Fatalf("files = %d, want 1", len(files))
	}
	fc := files[0]
	if fc.OldPath != "pkg/old_name.go" || fc.NewPath != "pkg/new_name.go" {
		t.Errorf("paths = %q -> %q", fc.OldPath, fc.NewPath)
	}
	if fc.Kind != model.ChangeRenamed {
		t.Errorf("Kind = %q, want %q", fc.Kind, model.ChangeRenamed)
	}
	if fc.Language != model.LangGo {
		t.Errorf("Language = %q, want %q", fc.Language, model.LangGo)
	}
	if len(fc.Hunks) != 0 {
		t.Errorf("hunks = %d, want 0 for a 100%% rename", len(fc.Hunks))
	}
}

func TestParseRenameWithEdits(t *testing.T) {
	const diff = `diff --git a/old.go b/new.go
similarity index 80%
rename from old.go
rename to new.go
index 1111111..2222222 100644
--- a/old.go
+++ b/new.go
@@ -1,3 +1,3 @@
 package p
 
-const X = 1
+const X = 2
`
	files, err := ParseUnified(strings.NewReader(diff))
	if err != nil {
		t.Fatalf("ParseUnified: %v", err)
	}
	if len(files) != 1 {
		t.Fatalf("files = %d, want 1", len(files))
	}
	fc := files[0]
	if fc.Kind != model.ChangeRenamed {
		t.Errorf("Kind = %q, want %q", fc.Kind, model.ChangeRenamed)
	}
	if fc.OldPath != "old.go" || fc.NewPath != "new.go" {
		t.Errorf("paths = %q -> %q", fc.OldPath, fc.NewPath)
	}
	if len(fc.Hunks) != 1 {
		t.Fatalf("hunks = %d, want 1", len(fc.Hunks))
	}
	want := []model.Line{
		{Kind: model.LineContext, OldLine: 1, NewLine: 1, Text: "package p"},
		{Kind: model.LineContext, OldLine: 2, NewLine: 2, Text: ""},
		{Kind: model.LineRemoved, OldLine: 3, NewLine: 0, Text: "const X = 1"},
		{Kind: model.LineAdded, OldLine: 0, NewLine: 3, Text: "const X = 2"},
	}
	if !slices.Equal(fc.Hunks[0].Lines, want) {
		t.Errorf("Lines mismatch\ngot:\n%s\nwant:\n%s", formatLines(fc.Hunks[0].Lines), formatLines(want))
	}
}

func TestParseBinary(t *testing.T) {
	files := parseFixture(t, "binary.diff")
	if len(files) != 1 {
		t.Fatalf("files = %d, want 1", len(files))
	}
	fc := files[0]
	if fc.OldPath != "x.bin" || fc.NewPath != "x.bin" {
		t.Errorf("paths = %q -> %q", fc.OldPath, fc.NewPath)
	}
	if fc.Kind != model.ChangeModified {
		t.Errorf("Kind = %q, want %q", fc.Kind, model.ChangeModified)
	}
	if !fc.Binary {
		t.Error("Binary = false, want true")
	}
	if len(fc.Hunks) != 0 {
		t.Errorf("hunks = %d, want 0", len(fc.Hunks))
	}
}

func TestParseNewFile(t *testing.T) {
	files := parseFixture(t, "new_file.diff")
	if len(files) != 1 {
		t.Fatalf("files = %d, want 1", len(files))
	}
	fc := files[0]
	if fc.OldPath != "brand.go" || fc.NewPath != "brand.go" {
		t.Errorf("paths = %q -> %q, want brand.go -> brand.go (not /dev/null)", fc.OldPath, fc.NewPath)
	}
	if fc.Kind != model.ChangeAdded {
		t.Errorf("Kind = %q, want %q", fc.Kind, model.ChangeAdded)
	}
	if fc.Language != model.LangGo {
		t.Errorf("Language = %q, want %q", fc.Language, model.LangGo)
	}
	if len(fc.Hunks) != 1 {
		t.Fatalf("hunks = %d, want 1", len(fc.Hunks))
	}
	h := fc.Hunks[0]
	if h.OldStart != 0 || h.OldCount != 0 || h.NewStart != 1 || h.NewCount != 3 {
		t.Errorf("hunk range = -%d,%d +%d,%d", h.OldStart, h.OldCount, h.NewStart, h.NewCount)
	}
	want := []model.Line{
		{Kind: model.LineAdded, OldLine: 0, NewLine: 1, Text: "package brand"},
		{Kind: model.LineAdded, OldLine: 0, NewLine: 2, Text: ""},
		{Kind: model.LineAdded, OldLine: 0, NewLine: 3, Text: "func New() {}"},
	}
	if !slices.Equal(h.Lines, want) {
		t.Errorf("Lines mismatch\ngot:\n%s\nwant:\n%s", formatLines(h.Lines), formatLines(want))
	}
}

func TestParseDelete(t *testing.T) {
	files := parseFixture(t, "delete.diff")
	if len(files) != 1 {
		t.Fatalf("files = %d, want 1", len(files))
	}
	fc := files[0]
	if fc.OldPath != "gone.py" || fc.NewPath != "gone.py" {
		t.Errorf("paths = %q -> %q, want gone.py -> gone.py (not /dev/null)", fc.OldPath, fc.NewPath)
	}
	if fc.Kind != model.ChangeDeleted {
		t.Errorf("Kind = %q, want %q", fc.Kind, model.ChangeDeleted)
	}
	if fc.Language != model.LangPython {
		t.Errorf("Language = %q, want %q", fc.Language, model.LangPython)
	}
	if len(fc.Hunks) != 1 {
		t.Fatalf("hunks = %d, want 1", len(fc.Hunks))
	}
	want := []model.Line{
		{Kind: model.LineRemoved, OldLine: 1, NewLine: 0, Text: `print("bye")`},
		{Kind: model.LineRemoved, OldLine: 2, NewLine: 0, Text: ""},
		{Kind: model.LineRemoved, OldLine: 3, NewLine: 0, Text: "x = 1"},
	}
	if !slices.Equal(fc.Hunks[0].Lines, want) {
		t.Errorf("Lines mismatch\ngot:\n%s\nwant:\n%s", formatLines(fc.Hunks[0].Lines), formatLines(want))
	}
}

func TestParseNoNewlineMarkerIsNotALine(t *testing.T) {
	files := parseFixture(t, "no_newline.diff")
	if len(files) != 1 {
		t.Fatalf("files = %d, want 1", len(files))
	}
	if len(files[0].Hunks) != 1 {
		t.Fatalf("hunks = %d, want 1", len(files[0].Hunks))
	}
	got := files[0].Hunks[0].Lines
	for _, line := range got {
		if strings.Contains(line.Text, "No newline") {
			t.Errorf("marker became a Line: %+v", line)
		}
	}
	want := []model.Line{
		{Kind: model.LineContext, OldLine: 1, NewLine: 1, Text: "package nonl"},
		{Kind: model.LineContext, OldLine: 2, NewLine: 2, Text: ""},
		{Kind: model.LineRemoved, OldLine: 3, NewLine: 0, Text: "const X = 1"},
		{Kind: model.LineAdded, OldLine: 0, NewLine: 3, Text: "const X = 2"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("Lines mismatch\ngot:\n%s\nwant:\n%s", formatLines(got), formatLines(want))
	}
}

func TestParseMalformedHunkHeader(t *testing.T) {
	const input = `diff --git a/x.go b/x.go
--- a/x.go
+++ b/x.go
@@ not a hunk @@
+foo
`
	_, err := ParseUnified(strings.NewReader(input))
	if err == nil {
		t.Fatal("expected error for malformed hunk header")
	}
	if !strings.Contains(err.Error(), "@@ not a hunk @@") {
		t.Errorf("error %q does not name the offending line", err)
	}
}

func TestParseHunkMissingCountMeansOne(t *testing.T) {
	const diff = `diff --git a/x.go b/x.go
--- a/x.go
+++ b/x.go
@@ -1 +1 @@
-old
+new
`
	files, err := ParseUnified(strings.NewReader(diff))
	if err != nil {
		t.Fatalf("ParseUnified: %v", err)
	}
	if len(files) != 1 || len(files[0].Hunks) != 1 {
		t.Fatalf("got %d files", len(files))
	}
	h := files[0].Hunks[0]
	if h.OldStart != 1 || h.OldCount != 1 || h.NewStart != 1 || h.NewCount != 1 {
		t.Errorf("range = -%d,%d +%d,%d, want -1,1 +1,1", h.OldStart, h.OldCount, h.NewStart, h.NewCount)
	}
	want := []model.Line{
		{Kind: model.LineRemoved, OldLine: 1, NewLine: 0, Text: "old"},
		{Kind: model.LineAdded, OldLine: 0, NewLine: 1, Text: "new"},
	}
	if !slices.Equal(h.Lines, want) {
		t.Errorf("Lines mismatch\ngot:\n%s\nwant:\n%s", formatLines(h.Lines), formatLines(want))
	}
}

func TestParseHunksWithoutFileHeaders(t *testing.T) {
	const body = `@@ -1,3 +1,4 @@
 package p
 
+import "fmt"
 func F() {}
`
	hunks, err := ParseHunks(body)
	if err != nil {
		t.Fatalf("ParseHunks: %v", err)
	}
	if len(hunks) != 1 {
		t.Fatalf("hunks = %d, want 1", len(hunks))
	}
	want := []model.Line{
		{Kind: model.LineContext, OldLine: 1, NewLine: 1, Text: "package p"},
		{Kind: model.LineContext, OldLine: 2, NewLine: 2, Text: ""},
		{Kind: model.LineAdded, OldLine: 0, NewLine: 3, Text: `import "fmt"`},
		{Kind: model.LineContext, OldLine: 3, NewLine: 4, Text: "func F() {}"},
	}
	if !slices.Equal(hunks[0].Lines, want) {
		t.Errorf("Lines mismatch\ngot:\n%s\nwant:\n%s", formatLines(hunks[0].Lines), formatLines(want))
	}
}

func TestParseHunksEmpty(t *testing.T) {
	hunks, err := ParseHunks("")
	if err != nil {
		t.Fatalf("ParseHunks empty: %v", err)
	}
	if len(hunks) != 0 {
		t.Errorf("hunks = %d, want 0", len(hunks))
	}
}

func TestParseQuotedPaths(t *testing.T) {
	files := parseFixture(t, "quoted_paths.diff")
	if len(files) != 3 {
		t.Fatalf("files = %d, want 3", len(files))
	}

	space := files[0]
	if space.OldPath != "src/foo bar.c" || space.NewPath != "src/foo bar.c" {
		t.Errorf("space paths = %q -> %q, want src/foo bar.c -> src/foo bar.c", space.OldPath, space.NewPath)
	}
	if strings.Contains(space.OldPath, `"`) || strings.Contains(space.NewPath, `\`) {
		t.Errorf("space paths still quoted or escaped: %q -> %q", space.OldPath, space.NewPath)
	}
	if space.Kind != model.ChangeModified {
		t.Errorf("space Kind = %q, want %q", space.Kind, model.ChangeModified)
	}
	if len(space.Hunks) != 1 {
		t.Fatalf("space hunks = %d, want 1", len(space.Hunks))
	}
	h := space.Hunks[0]
	if h.Header != "@@ -1,3 +1,4 @@" {
		t.Errorf("space Header = %q", h.Header)
	}
	if h.OldStart != 1 || h.OldCount != 3 || h.NewStart != 1 || h.NewCount != 4 {
		t.Errorf("space hunk range = -%d,%d +%d,%d, want -1,3 +1,4", h.OldStart, h.OldCount, h.NewStart, h.NewCount)
	}
	wantLines := []model.Line{
		{Kind: model.LineContext, OldLine: 1, NewLine: 1, Text: "int foo(void) {"},
		{Kind: model.LineAdded, OldLine: 0, NewLine: 2, Text: "\treturn 1;"},
		{Kind: model.LineContext, OldLine: 2, NewLine: 3, Text: "\treturn 0;"},
		{Kind: model.LineContext, OldLine: 3, NewLine: 4, Text: "}"},
	}
	if !slices.Equal(h.Lines, wantLines) {
		t.Errorf("space Lines mismatch\ngot:\n%s\nwant:\n%s", formatLines(h.Lines), formatLines(wantLines))
	}

	renamed := files[1]
	if renamed.OldPath != "old name.c" || renamed.NewPath != "new name.c" {
		t.Errorf("rename paths = %q -> %q, want old name.c -> new name.c", renamed.OldPath, renamed.NewPath)
	}
	if strings.Contains(renamed.OldPath, `"`) || strings.Contains(renamed.NewPath, `"`) {
		t.Errorf("rename paths still quoted: %q -> %q", renamed.OldPath, renamed.NewPath)
	}
	if renamed.Kind != model.ChangeRenamed {
		t.Errorf("rename Kind = %q, want %q", renamed.Kind, model.ChangeRenamed)
	}

	octal := files[2]
	if octal.OldPath != "src/café.c" || octal.NewPath != "src/café.c" {
		t.Errorf("octal paths = %q -> %q, want src/café.c -> src/café.c", octal.OldPath, octal.NewPath)
	}
	if strings.Contains(octal.OldPath, `\`) || strings.Contains(octal.NewPath, `\`) {
		t.Errorf("octal paths still escaped: %q -> %q", octal.OldPath, octal.NewPath)
	}
}

func TestUnquotePath(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    string
		wantErr string
	}{
		{name: "unquoted passthrough", in: "src/foo.c", want: "src/foo.c"},
		{name: "escaped backslash", in: `"foo\\bar"`, want: `foo\bar`},
		{name: "escaped quote", in: `"foo\"bar"`, want: `foo"bar`},
		{name: "tab", in: `"foo\tbar"`, want: "foo\tbar"},
		{name: "octal utf-8", in: `"caf\303\251"`, want: "café"},
		{name: "truncated escape", in: `"abc\"`, wantErr: `\`},
		{name: "unknown escape", in: `"foo\xbar"`, wantErr: `\x`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := unquotePath(tc.in)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("unquotePath(%q) = %q, want error naming %q", tc.in, got, tc.wantErr)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("error %q does not name %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unquotePath(%q): %v", tc.in, err)
			}
			if got != tc.want {
				t.Errorf("unquotePath(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestParseMixedQuotedAndUnquoted(t *testing.T) {
	const diff = `diff --git "a/src/foo bar.c" "b/src/foo bar.c"
index 1111111..2222222 100644
--- "a/src/foo bar.c"
+++ "b/src/foo bar.c"
@@ -1,3 +1,3 @@
 int foo(void) {
-	return 0;
+	return 1;
 }
diff --git a/hello.go b/hello.go
index 1111111..2222222 100644
--- a/hello.go
+++ b/hello.go
@@ -1,3 +1,3 @@
 package hello
 
-const X = 1
+const X = 2
`
	files, err := ParseUnified(strings.NewReader(diff))
	if err != nil {
		t.Fatalf("ParseUnified: %v", err)
	}
	if len(files) != 2 {
		t.Fatalf("files = %d, want 2", len(files))
	}
	if files[0].OldPath != "src/foo bar.c" || files[0].NewPath != "src/foo bar.c" {
		t.Errorf("quoted paths = %q -> %q, want src/foo bar.c -> src/foo bar.c", files[0].OldPath, files[0].NewPath)
	}
	if files[1].OldPath != "hello.go" || files[1].NewPath != "hello.go" {
		t.Errorf("unquoted paths = %q -> %q, want hello.go -> hello.go", files[1].OldPath, files[1].NewPath)
	}
}

func TestParseUnquotedPathWithSpace(t *testing.T) {
	const diff = `diff --git a/src/foo bar.c b/src/foo bar.c
index 1111111..2222222 100644
--- a/src/foo bar.c
+++ b/src/foo bar.c
@@ -1,3 +1,3 @@
 int foo(void) {
-	return 0;
+	return 1;
 }
`
	files, err := ParseUnified(strings.NewReader(diff))
	if err != nil {
		t.Fatalf("ParseUnified: %v", err)
	}
	if len(files) != 1 {
		t.Fatalf("files = %d, want 1", len(files))
	}
	if files[0].OldPath != "src/foo bar.c" || files[0].NewPath != "src/foo bar.c" {
		t.Errorf("paths = %q -> %q, want src/foo bar.c -> src/foo bar.c", files[0].OldPath, files[0].NewPath)
	}
}

func TestParseUnquotedSpaceInNewPathOnly(t *testing.T) {
	const diff = "diff --git a/foo.c b/foo bar.c\n"
	files, err := ParseUnified(strings.NewReader(diff))
	if err != nil {
		t.Fatalf("ParseUnified: %v", err)
	}
	if len(files) != 1 {
		t.Fatalf("files = %d, want 1", len(files))
	}
	if files[0].OldPath != "foo.c" || files[0].NewPath != "foo bar.c" {
		t.Errorf("paths = %q -> %q, want foo.c -> foo bar.c", files[0].OldPath, files[0].NewPath)
	}
}

func TestParseUnquotedSpaceInOldPathOnly(t *testing.T) {
	// Token scan of this unquoted header is ambiguous (first token stops at
	// the space in a/foo bar.c). The " b/" fallback can still recover it
	// because " bar.c" is not the separator " b/". Stock git quotes such paths.
	const diff = "diff --git a/foo bar.c b/foo.c\n"
	files, err := ParseUnified(strings.NewReader(diff))
	if err != nil {
		t.Fatalf("ParseUnified: %v", err)
	}
	if len(files) != 1 {
		t.Fatalf("files = %d, want 1", len(files))
	}
	if files[0].OldPath != "foo bar.c" || files[0].NewPath != "foo.c" {
		t.Errorf("paths = %q -> %q, want foo bar.c -> foo.c", files[0].OldPath, files[0].NewPath)
	}
}

func TestParseQuotedPathsRejectLeftover(t *testing.T) {
	const diff = `diff --git "a/foo.c" "b/foo.c" leftover`
	_, err := ParseUnified(strings.NewReader(diff))
	if err == nil {
		t.Fatal("ParseUnified: want error naming leftover text")
	}
	if !strings.Contains(err.Error(), "leftover") {
		t.Errorf("error %q does not name leftover text", err)
	}
}

func formatLines(lines []model.Line) string {
	var b strings.Builder
	for _, l := range lines {
		kind := "?"
		switch l.Kind {
		case model.LineContext:
			kind = "ctx"
		case model.LineAdded:
			kind = "add"
		case model.LineRemoved:
			kind = "rem"
		}
		fmt.Fprintf(&b, "%s\t%q\told=%d new=%d\n", kind, l.Text, l.OldLine, l.NewLine)
	}
	return b.String()
}
