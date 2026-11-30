package syntax

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/go-quicktest/qt"
)

func TestEscapeEdgeRoundTrip(t *testing.T) {
	t.Parallel()
	const printf = "printf '<%s>\\n' "
	for _, tc := range []struct {
		name, source, want string
		langs              LangVariant
		wantZsh            string
	}{
		{"parameter operand", "unset x\nif :; then\n    " + printf + "\"$\\\n{x:-ok}\"\nfi\n", "<ok>\n", langResolvedVariants &^ LangZsh, ""},
		{"Bats parameter operand", "@test \"operand\" {\n    unset x\n    " + printf + "\"$\\\n{x:-ok}\"\n}\n", "<ok>\n", LangBats, ""},
		{"Zsh literal operand", "unset x\nif :; then\n    " + printf + "\"$\\\n{x:-ok}\"\nfi\n", "<{x:-ok}>\n", LangZsh, ""},
		{"arithmetic opener", printf + "$\\\n(\\\n(1+2))\n", "<3>\n", langResolvedVariants, ""},
		{"arithmetic opener after parenthesis", printf + "$(\\\n(1+2))\n", "<3>\n", langResolvedVariants, ""},
		{"arithmetic closer", printf + "$\\\n((1)\\\n)\n", "<1>\n", langResolvedVariants &^ LangZsh, ""},
		{"comment before command", "echo A # x\\\r\necho B\n", "A\nB\n", langResolvedVariants, ""},
		{"comment before heredoc", "cat <<EOF # x\\\r\nbody\nEOF\n", "body\n", langResolvedVariants, ""},
		{"quoted command", "x=ok; " + printf + "\"$\\\n(printf fine)\"\n", "<fine>\n", langResolvedVariants, "<$(printf fine)>\n"},
		{"quoted arithmetic", printf + "\"$\\\n((1+2))\"\n", "<3>\n", langResolvedVariants, "<$((1+2))>\n"},
		{"quoted braces", "x=ok; " + printf + "\"$\\\n{x}\"\n", "<ok>\n", langResolvedVariants, "<{x}>\n"},
		{"Zsh quoted brackets", printf + "\"$\\\n[1+2]\"\n", "<$[1+2]>\n", LangZsh, ""},
		{"Zsh heredoc expansion", "x=ok; cat <<EOF\n$\\\n(printf fine)\n$\\\n{x}\nEOF\n", "fine\nok\n", LangZsh, ""},
		{"quoted heredoc delimiter", "cat <<\"$\\\n{x}\"\nbody\n${x}\n", "body\n", langResolvedVariants, ""},
		{"CR after backslash pair", printf + "a\\\\\r\necho next\n", "<a\\\r>\nnext\n", langResolvedVariants, ""},
		{"escaped CR in delimiter", "cat <<EOF\\\r\nbody\nEOF\r\n", "body\n", langResolvedVariants, ""},
		{"quoted CR in delimiter", "cat <<'EOF\r'\nbody\nEOF\r\n", "body\n", langResolvedVariants, ""},
		{"split parameter operator", "unset x; " + printf + "\"${x:\\\n-1}\"\n", "<1>\n", langResolvedVariants, ""},
		{"continued parameter prefix", "x=abc; " + printf + "\"${\\\n#x}\"\n", "<3>\n", langResolvedVariants, ""},
		{"continued parameter position", "x=ok; echo $\\\n{\\\nx}\n", "ok\n", langResolvedVariants, ""},
	} {
		for lang := range tc.langs.bits() {
			t.Run(tc.name+"/"+lang.String(), func(t *testing.T) {
				t.Parallel()
				parser := NewParser(Variant(lang), KeepComments(true))
				printer := NewPrinter()
				sources := []string{tc.source}
				for pass := range 3 {
					file, err := parser.Parse(newStrictReader(sources[pass]), "")
					qt.Assert(t, qt.IsNil(err), qt.Commentf("format %d:\n%s", pass, sources[pass]))
					switch tc.name {
					case "continued parameter position":
						if pass == 0 {
							param := file.Stmts[1].Cmd.(*CallExpr).Args[1].Parts[0].(*ParamExp)
							qt.Check(t, qt.Equals(param.Param.Pos(), NewPos(17, 3, 1)))
						}
					case "quoted command":
						part := file.Stmts[1].Cmd.(*CallExpr).Args[2].Parts[0].(*DblQuoted).Parts[0]
						_, substitution := part.(*CmdSubst)
						qt.Check(t, qt.Equals(substitution, lang != LangZsh))
					case "arithmetic closer":
						if pass == 0 {
							part := file.Stmts[0].Cmd.(*CallExpr).Args[2].Parts[0].(*ArithmExp)
							qt.Check(t, qt.Equals(part.End(), NewPos(uint(len(tc.source)-1), 3, 2)))
						}
					}
					if pass < 2 {
						printed, err := strPrint(printer, file)
						qt.Assert(t, qt.IsNil(err))
						sources = append(sources, printed)
					}
				}
				qt.Check(t, qt.Equals(sources[2], sources[1]))
				t.Run("shell", func(t *testing.T) {
					want := tc.want
					if lang == LangZsh && tc.wantZsh != "" {
						want = tc.wantZsh
					}
					usesLiteralCR := strings.Contains(want, "\r") ||
						tc.name == "escaped CR in delimiter" || tc.name == "quoted CR in delimiter"
					if runtime.GOOS == "windows" && lang.in(langBashLike) && usesLiteralCR {
						t.Skip("Git Bash removes carriage returns while reading source")
					}
					dialect := lang
					if dialect == LangBats {
						dialect = LangBash
					}
					shell := externalShells[dialect]
					shell.require(t)
					dir := t.TempDir()
					for i, src := range sources {
						if tc.name == "Bats parameter operand" {
							// Bash runs the test body as a function.
							src = strings.Replace(src, "@test \"operand\"", "test_operand()", 1) + "test_operand\n"
						}
						var args []string
						if shell.cmd == "zsh" {
							args = []string{"-f"}
						}
						cmd := exec.CommandContext(t.Context(), shell.cmd, args...)
						cmd.Dir = dir
						if shell.cmd == "zsh" {
							cmd.Env = append(cmd.Environ(), "TMPPREFIX="+filepath.Join(dir, "zsh"))
						}
						cmd.Stdin = strings.NewReader(src)
						var stderr bytes.Buffer
						cmd.Stderr = &stderr
						got, err := cmd.Output()
						qt.Assert(t, qt.IsNil(err), qt.Commentf("format %d stderr: %s", i, &stderr))
						qt.Check(t, qt.Equals(stderr.String(), ""))
						qt.Check(t, qt.Equals(string(got), want), qt.Commentf("format %d:\n%s", i, src))
					}
				})
			})
		}
	}
}

func TestEscapeEdgeReviewBaseline(t *testing.T) {
	t.Parallel()
	const printf = "printf '<%s>\\n' "
	for _, tc := range []struct {
		name, source, printed, wantErr string
		lang                           LangVariant
	}{
		{"bracket delimiter", "cat <<\"$\\\n[x]\"\nbody\n$[x]\n", "cat <<\"\\$\\\n[x]\"\nbody\n\\$[x]\n", "", LangBash},
		{"parenthesis delimiter", "cat <<\"$\\\n(x)\"\nbody\n$(x)\n", "cat <<\"\\$\\\n(x)\"\nbody\n\\$(x)\n", "", LangBash},
		{"split subshell opener", printf + "$(\\\n(printf first); printf second)\n", "", "not a valid arithmetic operator", LangBash},
		{"heredoc arithmetic", "cat <<EOF\n$\\\n[1+2]\nEOF\n", "cat <<EOF\n\\$[1+2]\nEOF\n", "", LangZsh},
		{"unquoted bracket arithmetic", printf + "$\\\n[1+2]\n", printf + "\\$[1+2]\n", "", LangZsh},
		{"quoted parameter operand", "x=ok; " + printf + "\"${x:+$\\\n(printf fine)}\"\n", "x=ok\n" + printf + "\"${x:+$(\n\tprintf fine\n)}\"\n", "", LangZsh},
		{"mksh slice", "x=ok; if :; then\n    " + printf + "\"$\\\n{x:0:2}\"\nfi\n", "x=ok\nif :; then\n\t" + printf + "\"${x:\\\n\t0:2}\"\nfi\n", "", LangMirBSDKorn},
		{"split length prefix", "x=abc; " + printf + "\"${#\\\nx}\"\n", "", "cannot be followed by a word", LangBash},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			file, err := NewParser(Variant(tc.lang)).Parse(newStrictReader(tc.source), "")
			if tc.wantErr != "" {
				qt.Assert(t, qt.IsNotNil(err))
				qt.Check(t, qt.IsTrue(strings.Contains(err.Error(), tc.wantErr)))
				return
			}
			qt.Assert(t, qt.IsNil(err))
			printed, err := strPrint(NewPrinter(), file)
			qt.Assert(t, qt.IsNil(err))
			qt.Check(t, qt.Equals(printed, tc.printed))
		})
	}

	t.Run("special parameter end", func(t *testing.T) {
		src := "false\n" + printf + "\"${?\\\n}\"\n"
		file, err := NewParser().Parse(newStrictReader(src), "")
		qt.Assert(t, qt.IsNil(err))
		param := file.Stmts[1].Cmd.(*CallExpr).Args[2].Parts[0].(*DblQuoted).Parts[0].(*ParamExp)
		qt.Check(t, qt.Equals(param.Param.End(), NewPos(27, 2, 21)))
	})
}
