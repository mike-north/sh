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
		nameIndex, nameCount         int
	}{
		{"", "f a{b,c} $" + continued + continued + "()", "ab\nac\n", "BODY\nBODY\n", 1, 3},
		{": > filename\n", "f file* $" + continued + continued + "()", "filename\n", "BODY\n", 1, 3},
		{"HOME=/custom-home\n", "f ~ $" + continued + continued + "()", "/custom-home\n", "BODY\n", 1, 3},
		{"", "function f a{b,c}()", "ab\nac\n", "BODY\nBODY\n", 1, 2},
		{": > filename\n", "file*()", "filename\n", "BODY\n", 0, 1},
	} {
		t.Run(tc.header, func(t *testing.T) {
			t.Parallel()
			const lang = syntax.LangZsh
			src := tc.setup + tc.header + " printf 'BODY\\n'\n" + tc.calls
			file := parseContinuation(t, lang, src)
			decl := file.Stmts[len(file.Stmts)-strings.Count(tc.calls, "\n")-1].Cmd.(*syntax.FuncDecl)
			qt.Check(t, qt.IsNil(decl.Name))
			qt.Assert(t, qt.HasLen(decl.Names, tc.nameCount))
			qt.Check(t, qt.IsNil(decl.Names[tc.nameIndex]))
			var word *syntax.Word
			for node := range syntax.Preorder(decl) {
				if w, ok := node.(*syntax.Word); ok {
					word = w
					break
				}
			}
			qt.Assert(t, qt.IsNotNil(word))
			qt.Check(t, qt.Equals(src[word.Pos().Offset():word.End().Offset()], word.Lit()))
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
			if lang == syntax.LangPOSIX {
				qt.Check(t, qt.HasLen(file.Stmts, 2))
				qt.Check(t, qt.IsNotNil(r.Hdoc))
				qt.Check(t, qt.Equals(r.ClosePos, syntax.NewPos(66, 6, 1)))
				qt.Check(t, qt.Equals(r.CloseEnd, syntax.NewPos(69, 6, 4)))
			} else {
				qt.Check(t, qt.HasLen(file.Stmts, 4))
				qt.Check(t, qt.IsNil(r.Hdoc))
				qt.Check(t, qt.Equals(r.ClosePos, syntax.NewPos(41, 3, 1)))
				qt.Check(t, qt.Equals(r.CloseEnd, syntax.NewPos(46, 4, 3)))
			}
			formatted := formatContinuation(t, lang, file)
			qt.Check(t, qt.Equals(formatContinuation(t, lang, parseContinuation(t, lang, formatted)), formatted))
		})
	}
}

func TestSplitArithmeticOperators(t *testing.T) {
	t.Parallel()
	for _, lang := range continuationVariants {
		t.Run(lang.String(), func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				left, right string
				op          syntax.BinAritOperator
			}{
				{"1 <", "= 2", syntax.Leq},
				{"1 =", "= 1", syntax.Eql},
				{"2 >", "= 1", syntax.Geq},
				{"2 *", "* 3", syntax.Pow},
				{"1 <", "< 2", syntax.Shl},
				{"a <" + continued + "<", "= 2", syntax.ShlAssgn},
			} {
				const prefix = "printf '<%s>\\n' \"$(" + continued + "("
				src := prefix + tc.left + continued + tc.right + "))\"\n"
				file := parseContinuation(t, lang, src)
				quoted := file.Stmts[0].Cmd.(*syntax.CallExpr).Args[2].Parts[0].(*syntax.DblQuoted)
				expr := quoted.Parts[0].(*syntax.ArithmExp).X.(*syntax.BinaryArithm)
				qt.Check(t, qt.Equals(expr.Op, tc.op))
				qt.Check(t, qt.Equals(expr.OpPos, syntax.NewPos(uint(len(prefix)+2), 2, 4)))
				formatted := formatContinuation(t, lang, file)
				qt.Check(t, qt.Equals(formatContinuation(t, lang, parseContinuation(t, lang, formatted)), formatted))
			}
		})
	}
}

func TestZshContinuedComputedFunctionName(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangZsh
	for _, prefix := range []string{"", "function "} {
		src := prefix + "f \"$(printf made)\" $" + continued + continued + "() printf 'BODY\\n'\nmade\n"
		file := parseContinuation(t, lang, src)
		decl := file.Stmts[0].Cmd.(*syntax.FuncDecl)
		qt.Assert(t, qt.HasLen(decl.Names, 3))
		qt.Check(t, qt.Equals(decl.Names[0].Value, "f"))
		qt.Check(t, qt.IsNil(decl.Names[1]))
		qt.Check(t, qt.Equals(decl.Names[2].Value, "$"))
		var subst *syntax.CmdSubst
		for node := range syntax.Preorder(decl) {
			if s, ok := node.(*syntax.CmdSubst); ok {
				subst = s
				break
			}
		}
		qt.Assert(t, qt.IsNotNil(subst))
		qt.Check(t, qt.Equals(src[subst.Pos().Offset():subst.End().Offset()], "$(printf made)"))
		formatted := formatContinuation(t, lang, file)
		qt.Check(t, qt.Equals(formatContinuation(t, lang, parseContinuation(t, lang, formatted)), formatted))
		for _, script := range []string{src, formatted} {
			stdout, stderr, err := syntax.RunZshContinuationOracle(t, t.TempDir(), script)
			qt.Assert(t, qt.IsNil(err), qt.Commentf("%s", stderr))
			qt.Check(t, qt.Equals(stderr, ""))
			qt.Check(t, qt.Equals(string(stdout), "BODY\n"))
		}
	}
}

func TestZshContinuedGroupBeforeSemicolon(t *testing.T) {
	t.Parallel()
	const src = "printf '<%s>\\n' \"$( : $" + continued + continued + "( :; printf Y))\"\n"
	// Known divergence. The semicolon ends the parenthesized word and
	// the first closing parenthesis ends the outer substitution. The
	// resulting word is not a balanced command substitution.
	_, err := syntax.NewParser(syntax.Variant(syntax.LangZsh)).Parse(strings.NewReader(src), "")
	qt.Check(t, qt.ErrorMatches(err, ".*terminates a Zsh parenthesized word"))
	stdout, stderr, err := syntax.RunZshContinuationOracle(t, t.TempDir(), src)
	qt.Assert(t, qt.IsNil(err), qt.Commentf("%s", stderr))
	qt.Check(t, qt.Equals(stderr, ""))
	qt.Check(t, qt.Equals(string(stdout), "<Y)>\n"))
}

func TestPrintZshComputedFunctionNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, source string
		opt          syntax.PrinterOption
	}{
		{"heredoc", "f \"$(cat <<EOF\nmade\nEOF\n)\"() printf 'BODY\\n'\nmade\n", syntax.SingleLine(true)},
		{"parameter boundary", "prefix=made\nf ${prefix}suffix() printf 'BODY\\n'\nmadesuffix\n", syntax.Minify(true)},
		{"bracket after parameter", "a=made\n: > made2\nf ${a}[2]() { printf 'BODY\\n'; }\nmade2\n", syntax.Minify(true)},
		{"colon after parameter", "a=foo/bar\nf ${a}:h() { printf 'BODY\\n'; }\n'foo/bar:h'\n", syntax.Minify(true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const lang = syntax.LangZsh
			file := parseContinuation(t, lang, tc.source)
			printer := syntax.NewPrinter(tc.opt)
			format := func(f *syntax.File) string {
				var printed strings.Builder
				qt.Assert(t, qt.IsNil(printer.Print(&printed, f)))
				return printed.String()
			}
			printed := format(file)
			qt.Check(t, qt.Equals(format(parseContinuation(t, lang, printed)), printed))
			for _, src := range []string{tc.source, printed} {
				stdout, stderr, err := syntax.RunZshContinuationOracle(t, t.TempDir(), src)
				qt.Assert(t, qt.IsNil(err), qt.Commentf("%s", stderr))
				qt.Check(t, qt.Equals(stderr, ""))
				qt.Check(t, qt.Equals(string(stdout), "BODY\n"))
			}
		})
	}
}

func TestKeepPaddingZshComputedFunctionName(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangZsh
	const src = "f \"$(printf ma; printf de)\"() { printf 'BODY\\n'; }\nmade\n"
	printer := syntax.NewPrinter(syntax.KeepPadding(true))
	format := func(input string) string {
		var out strings.Builder
		qt.Assert(t, qt.IsNil(printer.Print(&out, parseContinuation(t, lang, input))))
		return out.String()
	}
	printed := format(src)
	qt.Check(t, qt.Equals(format(printed), printed))
}

func TestKeepPaddingZshExpandingFunctionNameWithTab(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangZsh
	const src = "f p/*\\\t()    { :; }\n"
	file := parseContinuation(t, lang, src)
	printer := syntax.NewPrinter(syntax.KeepPadding(true))
	for range 2 {
		var printed strings.Builder
		qt.Assert(t, qt.IsNil(printer.Print(&printed, file)))
		qt.Check(t, qt.Equals(printed.String(), src))
		file = parseContinuation(t, lang, printed.String())
	}
}

func TestZshProcessSubstitutionAsFunctionName(t *testing.T) {
	t.Parallel()
	const src = "$(printf f)<(:)() { :; }\n"
	parser := syntax.NewParser(syntax.Variant(syntax.LangZsh))
	_, err := parser.Parse(strings.NewReader(src), "")
	qt.Check(t, qt.ErrorMatches(err, "1:1: invalid func name"))
	_, stderr, err := syntax.RunZshContinuationOracle(t, t.TempDir(), src)
	qt.Check(t, qt.IsNotNil(err))
	qt.Check(t, qt.IsTrue(strings.Contains(stderr, "process substitution <(:) cannot be used here")))
}

func TestSingleLineZshComputedFunctionName(t *testing.T) {
	t.Parallel()
	const src = "$(printf f; :)() :\n"
	file := parseContinuation(t, syntax.LangZsh, src)
	var printed strings.Builder
	qt.Assert(t, qt.IsNil(syntax.NewPrinter(syntax.SingleLine(true)).Print(&printed, file)))
	qt.Check(t, qt.Equals(printed.String(), src))
}

func TestSingleLineZshComputedNameWithHeredocAndFollowingStatement(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangZsh
	const src = "$(cat <<EOF\nmade\nEOF\n:)() { printf 'BODY\\n'; }\nmade\n"
	printer := syntax.NewPrinter(syntax.SingleLine(true))
	format := func(input string) string {
		var printed strings.Builder
		qt.Assert(t, qt.IsNil(printer.Print(&printed, parseContinuation(t, lang, input))))
		return printed.String()
	}
	printed := format(src)
	qt.Check(t, qt.Equals(format(printed), printed))
	for _, script := range []string{src, printed} {
		stdout, stderr, err := syntax.RunZshContinuationOracle(t, t.TempDir(), script)
		qt.Assert(t, qt.IsNil(err), qt.Commentf("%s", stderr))
		qt.Check(t, qt.Equals(stderr, ""))
		qt.Check(t, qt.Equals(string(stdout), "BODY\n"))
	}
}
