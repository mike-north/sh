package syntax_test

import (
	"strings"
	"testing"

	"github.com/go-quicktest/qt"

	"mvdan.cc/sh/v3/syntax"
)

func TestZshExpandingFunctionNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		setup, header, calls, stdout string
		nameIndex                    int
	}{
		{"", "f a{b,c} $" + continued + continued + "()", "ab\nac\n", "BODY\nBODY\n", 1},
		{": > filename\n", "f file* $" + continued + continued + "()", "filename\n", "BODY\n", 1},
		{"HOME=/custom-home\n", "f ~ $" + continued + continued + "()", "/custom-home\n", "BODY\n", 1},
		{"", "function f a{b,c}()", "ab\nac\n", "BODY\nBODY\n", 1},
		{": > filename\n", "file*()", "filename\n", "BODY\n", -1},
	} {
		t.Run(tc.header, func(t *testing.T) {
			t.Parallel()
			const lang = syntax.LangZsh
			src := tc.setup + tc.header + " printf 'BODY\\n'\n" + tc.calls
			file := parseContinuation(t, lang, src)
			decl := file.Stmts[len(file.Stmts)-strings.Count(tc.calls, "\n")-1].Cmd.(*syntax.FuncDecl)
			name := decl.Name
			if tc.nameIndex >= 0 {
				name = decl.Names[tc.nameIndex]
			}
			qt.Check(t, qt.IsNotNil(name)) // Currently misclassified as static.
			formatted := formatContinuation(t, lang, file)
			qt.Check(t, qt.Equals(formatContinuation(t, lang, parseContinuation(t, lang, formatted)), formatted))
			for _, script := range []string{src, formatted} {
				stdout, stderr, err := syntax.RunZshContinuationOracle(t, t.TempDir(), script)
				qt.Assert(t, qt.IsNil(err), qt.Commentf("%s", stderr))
				qt.Check(t, qt.Equals(stderr, ""))
				qt.Check(t, qt.Equals(string(stdout), tc.stdout))
			}
		})
	}
}

func TestContinuedTabStrippingHeredocCloser(t *testing.T) {
	t.Parallel()
	for _, lang := range continuationVariants {
		t.Run(lang.String(), func(t *testing.T) {
			t.Parallel()
			const src = "EOF() { printf 'EOF-RAN\\n'; }\ncat <<-EOF\nE" + continued + "OF\nprintf 'BETWEEN\\n'\nEOF\n"
			file := parseContinuation(t, lang, src)
			r := file.Stmts[1].Redirs[0]
			// Currently every dialect keeps the continued line in the body.
			qt.Check(t, qt.HasLen(file.Stmts, 2))
			qt.Check(t, qt.IsNotNil(r.Hdoc))
			qt.Check(t, qt.Equals(r.ClosePos, syntax.NewPos(66, 6, 1)))
			qt.Check(t, qt.Equals(r.CloseEnd, syntax.NewPos(69, 6, 4)))
			formatted := formatContinuation(t, lang, file)
			qt.Check(t, qt.Equals(formatContinuation(t, lang, parseContinuation(t, lang, formatted)), formatted))
		})
	}
}
