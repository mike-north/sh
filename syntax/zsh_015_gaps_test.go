package syntax_test

import (
	"os/exec"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/go-quicktest/qt"

	"mvdan.cc/sh/v3/syntax"
)

func TestZshContinuedGroupExpansion(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangZsh
	for _, tc := range []struct {
		tail, wantType, shellOutput string
	}{
		{"(printf INNER)", "*syntax.CmdSubst", "<INNER>\n"},
		{"((1+2))", "*syntax.ArithmExp", "<3>\n"},
		{"[1+2]", "*syntax.ArithmExp", "<3>\n"},
		{"{v:-INNER}", "*syntax.ParamExp", "<INNER>\n"},
	} {
		t.Run(tc.tail, func(t *testing.T) {
			t.Parallel()
			const prefix = "printf '<%s>\\n' $" + continued + continued + "(printf %s \""
			src := prefix + "$" + continued + tc.tail + "\")\n"
			dir := t.TempDir()
			for pass := range 3 {
				file := parseContinuation(t, lang, src)
				group := file.Stmts[0].Cmd.(*syntax.CallExpr).Args[2].Parts[0].(*syntax.CmdSubst)
				call := group.Stmts[0].Cmd.(*syntax.CallExpr)
				part := call.Args[2].Parts[0].(*syntax.DblQuoted).Parts[0]
				qt.Check(t, qt.Equals(typeName(part), tc.wantType))
				if pass == 0 {
					qt.Check(t, qt.Equals(part.Pos(), syntax.NewPos(uint(len(prefix)), 3, 13)))
					qt.Check(t, qt.Equals(part.End().Offset(), uint(len(src)-3)))
				}
				printed := formatContinuation(t, lang, file)
				if pass > 0 {
					qt.Check(t, qt.Equals(printed, src))
				}
				stdout, stderr, err := syntax.RunZshContinuationOracle(t, dir, src)
				qt.Assert(t, qt.IsNil(err), qt.Commentf("%s", stderr))
				qt.Check(t, qt.Equals(stderr, ""))
				qt.Check(t, qt.Equals(string(stdout), tc.shellOutput))
				src = printed
			}
		})
	}
}

func TestZshANSIQuotedHeredocEscape(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangZsh
	const source = "cat <<$'\\cA\\q'\nbody\ncA\\q\nprintf 'FAKE\\n'\ncAq\nprintf 'REAL\\n'\n"
	dir := t.TempDir()
	src := source
	for pass := range 3 {
		file := parseContinuation(t, lang, src)
		qt.Check(t, qt.HasLen(file.Stmts, 2))
		redir := file.Stmts[0].Redirs[0]
		qt.Check(t, qt.Equals(redir.Hdoc.Lit(), "body\ncA\\q\nprintf 'FAKE\\n'\n"))
		qt.Check(t, qt.Equals(redir.ClosePos, syntax.NewPos(41, 5, 1)))
		qt.Check(t, qt.Equals(redir.CloseEnd, syntax.NewPos(44, 5, 4)))
		printed := formatContinuation(t, lang, file)
		qt.Check(t, qt.Equals(printed, src))
		qt.Check(t, qt.Equals(formatContinuation(t, syntax.LangAuto, file), src))
		stdout, stderr, err := syntax.RunZshContinuationOracle(t, dir, src)
		qt.Assert(t, qt.IsNil(err), qt.Commentf("pass %d: %s", pass, stderr))
		qt.Check(t, qt.Equals(stderr, ""))
		qt.Check(t, qt.Equals(string(stdout), "body\ncA\\q\nprintf 'FAKE\\n'\nREAL\n"))
		src = printed
	}
}

func TestZshContinuedGroupCommandName(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangZsh
	src := "printf '%s\\n' $" + continued + continued + "((\"$" + continued + "(printf printf)\" INNER))\n"
	dir := t.TempDir()
	for pass := range 3 {
		file := parseContinuation(t, lang, src)
		group := file.Stmts[0].Cmd.(*syntax.CallExpr).Args[2].Parts[0].(*syntax.CmdSubst)
		sub := group.Stmts[0].Cmd.(*syntax.Subshell)
		call := sub.Stmts[0].Cmd.(*syntax.CallExpr)
		arg := call.Args[0].Parts[0].(*syntax.DblQuoted)
		qt.Assert(t, qt.Equals(typeName(arg.Parts[0]), "*syntax.CmdSubst"))
		inner := arg.Parts[0].(*syntax.CmdSubst).Stmts[0].Cmd.(*syntax.CallExpr)
		qt.Check(t, qt.Equals(inner.Args[1].Lit(), "printf"))
		stdout, stderr, err := syntax.RunZshContinuationOracle(t, dir, src)
		qt.Assert(t, qt.IsNil(err), qt.Commentf("%s", stderr))
		qt.Check(t, qt.Equals(stderr, ""))
		qt.Check(t, qt.Equals(string(stdout), "INNER\n"))
		printed := formatContinuation(t, lang, file)
		if pass > 0 {
			qt.Check(t, qt.Equals(printed, src))
		}
		src = printed
	}
}

func TestZshContinuedNestedLength(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangZsh
	for _, tc := range []struct {
		tail, wantType, stdout string
	}{
		{continued + "(printf X)", "*syntax.CmdSubst", "<1>\n"},
		{continued + "((1+2))", "*syntax.ArithmExp", "<1>\n"},
		{continued + "[1+2]", "*syntax.ArithmExp", "<1>\n"},
		{continued + "{missing:-XX}", "*syntax.ParamExp", "<2>\n"},
		{continued + continued + "((printf X))", "*syntax.CmdSubst", "<1>\n"},
	} {
		t.Run(tc.tail, func(t *testing.T) {
			t.Parallel()
			const prefix = "printf '<%s>\\n' ${" + continued + "#"
			src := prefix + "$" + tc.tail + "}\n"
			dir := t.TempDir()
			for pass := range 3 {
				file := parseContinuation(t, lang, src)
				param := file.Stmts[0].Cmd.(*syntax.CallExpr).Args[2].Parts[0].(*syntax.ParamExp)
				qt.Check(t, qt.IsTrue(param.Length))
				qt.Check(t, qt.IsNil(param.Param))
				qt.Assert(t, qt.Equals(typeName(param.NestedParam), tc.wantType))
				if pass == 0 {
					qt.Check(t, qt.Equals(param.NestedParam.Pos(), syntax.NewPos(uint(len(prefix)), 2, 2)))
					qt.Check(t, qt.Equals(param.NestedParam.End().Offset(), uint(len(src)-2)))
				}
				stdout, stderr, err := syntax.RunZshContinuationOracle(t, dir, src)
				qt.Assert(t, qt.IsNil(err), qt.Commentf("%s", stderr))
				qt.Check(t, qt.Equals(stderr, ""))
				qt.Check(t, qt.Equals(string(stdout), tc.stdout))
				printed := formatContinuation(t, lang, file)
				if pass > 0 {
					qt.Check(t, qt.Equals(printed, src))
				}
				src = printed
			}
		})
	}
	const quoted = "printf '<%s>\\n' \"${#" + "$" + continued + "(printf X)}\"\n"
	parser := syntax.NewParser(syntax.Variant(lang))
	_, err := parser.Parse(iotest.OneByteReader(strings.NewReader(quoted)), "")
	qt.Check(t, qt.ErrorMatches(err, "2:1: not a valid parameter expansion operator: .*"))
}

func TestZshContinuedArithmeticDelimiters(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangZsh
	const group = "printf '<%s>\\n' $" + continued + continued + "(printf %s \""
	for _, tc := range []struct {
		name, prefix, expansion, suffix, stdout string
		inGroup, splitCloser                    bool
	}{
		{"group opener", group, "$(" + continued + continued + "(1+2))", "\")\n", "<3>\n", true, false},
		{"group closer", group, "$" + continued + "((1+2)" + continued + ")", "\")\n", "<3>\n", true, true},
		{"length opener", "printf '<%s>\\n' ${#", "$" + continued + "(" + continued + "(1+2))", "}\n", "<1>\n", false, false},
		{"length expression", "printf '<%s>\\n' ${#", "$" + continued + "(((1+2)))", "}\n", "<1>\n", false, false},
		{"compact length expression", "printf '<%s>\\n' ${#", "$(((1+2)))", "}\n", "<1>\n", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := tc.prefix + tc.expansion + tc.suffix
			dir := t.TempDir()
			for pass := range 3 {
				file := parseContinuation(t, lang, src)
				part := file.Stmts[0].Cmd.(*syntax.CallExpr).Args[2].Parts[0]
				if tc.inGroup {
					call := part.(*syntax.CmdSubst).Stmts[0].Cmd.(*syntax.CallExpr)
					part = call.Args[2].Parts[0].(*syntax.DblQuoted).Parts[0]
				} else {
					part = part.(*syntax.ParamExp).NestedParam
				}
				arithmetic, ok := part.(*syntax.ArithmExp)
				qt.Assert(t, qt.IsTrue(ok), qt.Commentf("got %T", part))
				if pass == 0 {
					qt.Check(t, qt.Equals(arithmetic.Pos().Offset(), uint(len(tc.prefix))))
					qt.Check(t, qt.Equals(arithmetic.End().Offset(), uint(len(tc.prefix+tc.expansion))))
					qt.Check(t, qt.Equals(arithmetic.RightEnd.IsValid(), tc.splitCloser))
				}
				stdout, stderr, err := syntax.RunZshContinuationOracle(t, dir, src)
				qt.Assert(t, qt.IsNil(err), qt.Commentf("%s", stderr))
				qt.Check(t, qt.Equals(stderr, ""))
				qt.Check(t, qt.Equals(string(stdout), tc.stdout))
				printed := formatContinuation(t, lang, file)
				if pass > 0 {
					qt.Check(t, qt.Equals(printed, src))
				}
				src = printed
			}
		})
	}
}

func TestZshGroupArithmeticCommandFallback(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangZsh
	// Zsh's arithmetic probe falls back to a command and drops the
	// continued prefix, leaving the rest of the quoted word as text.
	src := "printf '<%s>\\n' $" + continued + continued + "(printf %s \"$((" +
		continued + "printf X); printf Y)\")\n"
	dir := t.TempDir()
	for pass := range 3 {
		file := parseContinuation(t, lang, src)
		group := file.Stmts[0].Cmd.(*syntax.CallExpr).Args[2].Parts[0].(*syntax.CmdSubst)
		call := group.Stmts[0].Cmd.(*syntax.CallExpr)
		parts := call.Args[2].Parts[0].(*syntax.DblQuoted).Parts
		qt.Assert(t, qt.HasLen(parts, 2))
		qt.Check(t, qt.Equals(typeName(parts[0]), "*syntax.CmdSubst"))
		qt.Check(t, qt.Equals(parts[1].(*syntax.Lit).Value, "; printf Y)"))
		stdout, stderr, err := syntax.RunZshContinuationOracle(t, dir, src)
		qt.Assert(t, qt.IsNil(err), qt.Commentf("%s", stderr))
		qt.Check(t, qt.Equals(stderr, ""))
		qt.Check(t, qt.Equals(string(stdout), "<X;>\n<printf>\n<Y)>\n"))
		printed := formatContinuation(t, lang, file)
		if pass > 0 {
			qt.Check(t, qt.Equals(printed, src))
		}
		src = printed
	}
}

func TestZshContinuedFunctionNames(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangZsh
	for _, tc := range []struct {
		spelling, wantName, invoke string
	}{
		{"\"quoted\"", "quoted", "quoted"},
		{"a\\ b", "a b", "'a b'"},
		{"'é'\" name\"", "é name", "'é name'"},
		{"\"\"", "", "''"},
		{"$'a\\tb'", "a\tb", "$'a\\tb'"},
	} {
		t.Run(tc.spelling, func(t *testing.T) {
			t.Parallel()
			src := "f " + tc.spelling + " $" + continued + continued + "() printf 'BODY\\n'\n" + tc.invoke + "\n"
			dir := t.TempDir()
			for pass := range 3 {
				stdout, stderr, err := syntax.RunZshContinuationOracle(t, dir, src)
				qt.Assert(t, qt.IsNil(err), qt.Commentf("%s", stderr))
				qt.Check(t, qt.Equals(stderr, ""))
				qt.Check(t, qt.Equals(string(stdout), "BODY\n"))
				file := parseContinuation(t, lang, src)
				decl := file.Stmts[0].Cmd.(*syntax.FuncDecl)
				qt.Assert(t, qt.HasLen(decl.Names, 3))
				qt.Check(t, qt.Equals(decl.Names[1].Value, tc.wantName))
				qt.Check(t, qt.Equals(decl.Names[1].Pos(), syntax.NewPos(2, 1, 3)))
				qt.Check(t, qt.Equals(decl.Names[1].End(), syntax.NewPos(uint(2+len(tc.spelling)), 1, uint(3+len(tc.spelling)))))
				qt.Check(t, qt.Equals(decl.Names[2].Value, "$"))
				printed := formatContinuation(t, lang, file)
				if pass > 0 {
					qt.Check(t, qt.Equals(printed, src))
				}
				src = printed
			}
		})
	}
}

func TestZshDynamicFunctionName(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangZsh
	for _, tc := range []struct {
		name, source string
		nameCount    int
	}{
		{"quoted glob fragment", ": > abname\nf \"ab\"* () printf 'BODY\\n'\nabname\n", 2},
		{"unquoted parameter", "bar=made\nfoo$bar(){ printf 'BODY\\n'; }\nfoomade\n", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			file := parseContinuation(t, lang, tc.source)
			decl := file.Stmts[1].Cmd.(*syntax.FuncDecl)
			qt.Check(t, qt.IsNil(decl.Name))
			qt.Assert(t, qt.HasLen(decl.Names, tc.nameCount))
			qt.Check(t, qt.IsNil(decl.Names[tc.nameCount-1]))
			printed := formatContinuation(t, lang, file)
			qt.Check(t, qt.Equals(formatContinuation(t, lang, parseContinuation(t, lang, printed)), printed))
			for _, src := range []string{tc.source, printed} {
				stdout, stderr, err := syntax.RunZshContinuationOracle(t, t.TempDir(), src)
				qt.Assert(t, qt.IsNil(err), qt.Commentf("%s", stderr))
				qt.Check(t, qt.Equals(stderr, ""))
				qt.Check(t, qt.Equals(string(stdout), "BODY\n"))
			}
		})
	}
}

func TestZshKeywordFunctionQuoteRemoval(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangZsh
	src := "function a\\ b \"quoted\" $" + continued + continued + "() printf 'BODY\\n'\n'a b'\nquoted\n"
	dir := t.TempDir()
	for pass := range 3 {
		file := parseContinuation(t, lang, src)
		decl := file.Stmts[0].Cmd.(*syntax.FuncDecl)
		qt.Check(t, qt.IsTrue(decl.RsrvWord))
		qt.Assert(t, qt.HasLen(decl.Names, 3))
		qt.Check(t, qt.Equals(decl.Names[0].Value, "a b"))
		qt.Check(t, qt.Equals(decl.Names[1].Value, "quoted"))
		qt.Check(t, qt.Equals(decl.Names[2].Value, "$"))
		stdout, stderr, err := syntax.RunZshContinuationOracle(t, dir, src)
		qt.Assert(t, qt.IsNil(err), qt.Commentf("%s", stderr))
		qt.Check(t, qt.Equals(stderr, ""))
		qt.Check(t, qt.Equals(string(stdout), "BODY\nBODY\n"))
		printed := formatContinuation(t, lang, file)
		if pass > 0 {
			qt.Check(t, qt.Equals(printed, src))
		}
		src = printed
	}
}

func TestMkshEmptyHeredocAtEOF(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangMirBSDKorn
	for _, tc := range []struct {
		name, source, body string
		reject             bool
	}{
		{"no final newline", "cat <<$'\\0'\nlast", "", true},
		{"final newline", "cat <<$'\\0'\nlast\n", "last\n", false},
		{"final escaped newline", "cat <<$'\\0'\nlast\\\n", "last\\\n", false},
		{"empty body", "cat <<$'\\0'\n", "", false},
		{"no opener newline", "cat <<$'\\0'", "", true},
		{"plain empty delimiter", "cat <<''\nlast\n", "last\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := tc.source
			if tc.reject {
				parser := syntax.NewParser(syntax.Variant(lang))
				_, err := parser.Parse(iotest.OneByteReader(strings.NewReader(src)), "")
				qt.Check(t, qt.ErrorMatches(err, "1:5: unclosed here-document .*"))
			} else {
				for range 3 {
					file := parseContinuation(t, lang, src)
					redir := file.Stmts[0].Redirs[0]
					qt.Check(t, qt.IsFalse(redir.ClosePos.IsValid()))
					qt.Check(t, qt.IsFalse(redir.CloseEnd.IsValid()))
					if tc.body == "" {
						qt.Check(t, qt.IsNil(redir.Hdoc))
					} else {
						qt.Check(t, qt.Equals(redir.Hdoc.Lit(), tc.body))
					}
					printed := formatContinuation(t, lang, file)
					qt.Check(t, qt.Equals(printed, src))
					src = printed
				}
			}
			t.Run("shell", func(t *testing.T) {
				path, err := exec.LookPath("mksh")
				if err != nil {
					t.Skip("mksh is unavailable")
				}
				cmd := exec.CommandContext(t.Context(), path, "-c", src)
				cmd.Args[0] = "mksh"
				cmd.Env = []string{"PATH=/usr/bin:/bin"}
				got, err := cmd.CombinedOutput()
				if tc.reject {
					var exit *exec.ExitError
					qt.Assert(t, qt.ErrorAs(err, &exit))
					qt.Check(t, qt.Equals(exit.ExitCode(), 1))
					qt.Check(t, qt.Equals(string(got), "E: mksh: here document '' unclosed\n"))
				} else {
					qt.Assert(t, qt.IsNil(err))
					qt.Check(t, qt.Equals(string(got), tc.body))
				}
			})
		})
	}
}
