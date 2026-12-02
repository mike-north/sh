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
		tail, wantType, shellOutput, formattedOutput string
	}{
		{"(printf INNER)", "*syntax.Lit", "<INNER>\n", "<$(printf>\n<INNER)>\n"},
		{"((1+2))", "*syntax.Lit", "<3>\n", "<$((1+2))>\n"},
		{"[1+2]", "*syntax.Lit", "<3>\n", "<$[1+2]>\n"},
		{"{v:-INNER}", "*syntax.Lit", "<INNER>\n", "<{v:-INNER}>\n"},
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
					offset := len(prefix)
					if strings.HasPrefix(tc.tail, "{") {
						offset += 1 + len(continued)
					}
					qt.Check(t, qt.Equals(part.Pos().Offset(), uint(offset)))
				}
				printed := formatContinuation(t, lang, file)
				if pass == 2 {
					qt.Check(t, qt.Equals(printed, src))
				}
				want := tc.shellOutput
				if pass > 0 {
					want = tc.formattedOutput
				}
				stdout, stderr, err := syntax.RunZshContinuationOracle(t, dir, src)
				qt.Assert(t, qt.IsNil(err), qt.Commentf("%s", stderr))
				qt.Check(t, qt.Equals(stderr, ""))
				qt.Check(t, qt.Equals(string(stdout), want))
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
		qt.Check(t, qt.HasLen(file.Stmts, 4))
		redir := file.Stmts[0].Redirs[0]
		qt.Check(t, qt.Equals(redir.Hdoc.Lit(), "body\n"))
		qt.Check(t, qt.Equals(redir.ClosePos, syntax.NewPos(20, 3, 1)))
		qt.Check(t, qt.Equals(redir.CloseEnd, syntax.NewPos(24, 3, 5)))
		printed := formatContinuation(t, lang, file)
		qt.Check(t, qt.Equals(printed, src))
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
		qt.Check(t, qt.Equals(typeName(arg.Parts[0]), "*syntax.Lit"))
		stdout, stderr, err := syntax.RunZshContinuationOracle(t, dir, src)
		qt.Assert(t, qt.IsNil(err), qt.Commentf("%s", stderr))
		if pass == 0 {
			qt.Check(t, qt.Equals(stderr, ""))
			qt.Check(t, qt.Equals(string(stdout), "INNER\n"))
		} else {
			qt.Check(t, qt.IsTrue(strings.Contains(stderr, "command not found: $(printf printf)")))
			qt.Check(t, qt.Equals(string(stdout), "\n"))
		}
		printed := formatContinuation(t, lang, file)
		if pass > 0 {
			qt.Check(t, qt.Equals(printed, src))
		}
		src = printed
	}
}

func TestZshContinuedNestedLength(t *testing.T) {
	t.Parallel()
	const source = "printf '<%s>\\n' \u0024{" + continued + "#$" + continued + "(printf X)}\n"
	parser := syntax.NewParser(syntax.Variant(syntax.LangZsh))
	_, err := parser.Parse(iotest.OneByteReader(strings.NewReader(source)), "")
	qt.Check(t, qt.ErrorMatches(err, "3:1: not a valid parameter expansion operator: .*"))
	stdout, stderr, err := syntax.RunZshContinuationOracle(t, t.TempDir(), source)
	qt.Assert(t, qt.IsNil(err), qt.Commentf("%s", stderr))
	qt.Check(t, qt.Equals(stderr, ""))
	qt.Check(t, qt.Equals(string(stdout), "<1>\n"))
}

func TestZshContinuedFunctionNames(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangZsh
	for _, tc := range []struct {
		spelling, wantName, invoke string
	}{
		{"\"quoted\"", "", "quoted"},
		{"a\\ b", "a\\ b", "'a b'"},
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
				if tc.wantName == "" {
					parser := syntax.NewParser(syntax.Variant(lang))
					_, err := parser.Parse(strings.NewReader(src), "")
					qt.Check(t, qt.ErrorMatches(err, "3:1: a command can only contain words and redirects; encountered .*"))
					break
				}
				file := parseContinuation(t, lang, src)
				decl := file.Stmts[0].Cmd.(*syntax.FuncDecl)
				qt.Assert(t, qt.HasLen(decl.Names, 3))
				qt.Check(t, qt.Equals(decl.Names[1].Value, tc.wantName))
				qt.Check(t, qt.Equals(decl.Names[1].Pos().Offset(), uint(2)))
				qt.Check(t, qt.Equals(decl.Names[1].End().Offset(), uint(2+len(tc.spelling))))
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

func TestMkshEmptyHeredocAtEOF(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangMirBSDKorn
	const prefix = "cat <<$'\\0'\nlast"
	for _, tc := range []struct{ name, suffix string }{
		{"no final newline", ""},
		{"final newline", "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := prefix + tc.suffix
			for range 3 {
				file := parseContinuation(t, lang, src)
				redir := file.Stmts[0].Redirs[0]
				qt.Check(t, qt.IsFalse(redir.ClosePos.IsValid()))
				qt.Check(t, qt.IsFalse(redir.CloseEnd.IsValid()))
				qt.Check(t, qt.Equals(redir.Hdoc.Lit(), "last"+tc.suffix))
				qt.Check(t, qt.Equals(formatContinuation(t, lang, file), src))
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
				if tc.suffix == "" {
					var exit *exec.ExitError
					qt.Assert(t, qt.ErrorAs(err, &exit))
					qt.Check(t, qt.Equals(exit.ExitCode(), 1))
					qt.Check(t, qt.Equals(string(got), "E: mksh: here document '' unclosed\n"))
				} else {
					qt.Assert(t, qt.IsNil(err))
					qt.Check(t, qt.Equals(string(got), "last\n"))
				}
			})
		})
	}
}
