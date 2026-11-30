package syntax

import (
	"os/exec"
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
		old                []string
	}{
		{"parameter operand", "unset x\nif :; then\n    " + printf + "\"$\\\n{x:-ok}\"\nfi\n", "<ok>\n", langResolvedVariants &^ LangZsh, "", []string{"<\tok>\n", "<\t\tok>\n"}},
		{"arithmetic opener", printf + "$\\\n(\\\n(1+2))\n", "<3>\n", langResolvedVariants, "", []string{"<>\n", "<>\n"}},
		{"arithmetic opener after parenthesis", printf + "$(\\\n(1+2))\n", "<3>\n", langResolvedVariants, "", []string{"<>\n", "<>\n"}},
		{"arithmetic closer", printf + "$\\\n((1)\\\n)\n", "<1>\n", langResolvedVariants &^ LangZsh, "", []string{"!reached "}},
		{"comment before command", "echo A # x\\\r\necho B\n", "A\nB\n", langResolvedVariants &^ LangZsh, "", []string{"A\nB\n", "A echo B\n"}},
		{"comment before heredoc", "cat <<EOF # x\\\r\nbody\nEOF\n", "body\n", langResolvedVariants, "", []string{"body\n", "!unclosed here-document"}},
		{"quoted command", "x=ok; " + printf + "\"$\\\n(printf fine)\"\n", "<fine>\n", langResolvedVariants, "<$(printf fine)>\n", []string{"<fine>\n", "<fine>\n"}},
		{"quoted arithmetic", printf + "\"$\\\n((1+2))\"\n", "<3>\n", langResolvedVariants, "<$((1+2))>\n", []string{"<3>\n", "<3>\n"}},
		{"quoted braces", "x=ok; " + printf + "\"$\\\n{x}\"\n", "<ok>\n", langResolvedVariants, "<{x}>\n", []string{"<ok>\n", "<ok>\n"}},
		{"quoted heredoc delimiter", "cat <<\"$\\\n{x}\"\nbody\n${x}\n", "body\n", langResolvedVariants, "", []string{"!expansions not allowed"}},
		{"CR after backslash pair", printf + "a\\\\\r\necho next\n", "<a\\\r>\nnext\n", langResolvedVariants, "", []string{"<a\\>\nnext\n", "<a\\>\nnext\n"}},
		{"escaped CR in delimiter", "cat <<EOF\\\r\nbody\nEOF\r\n", "body\n", langResolvedVariants, "", []string{"!unclosed here-document"}},
		{"split parameter operator", "unset x; " + printf + "\"${x:\\\n-1}\"\n", "<1>\n", LangBash | LangMirBSDKorn | LangZsh | LangBats, "", []string{"<>\n", "<>\n"}},
		{"split POSIX parameter operator", "unset x; " + printf + "\"${x:\\\n-1}\"\n", "<1>\n", LangPOSIX, "", []string{"!slicing is a"}},
		{"continued parameter prefix", "x=abc; " + printf + "\"${\\\n#x}\"\n", "<3>\n", langResolvedVariants &^ LangZsh, "", []string{"!invalid parameter name"}},
		{"continued parameter position", "x=ok; echo $\\\n{\\\nx}\n", "ok\n", langResolvedVariants, "", []string{"ok\n", "ok\n"}},
	} {
		for lang := range tc.langs.bits() {
			t.Run(tc.name+"/"+lang.String(), func(t *testing.T) {
				t.Parallel()
				parser := NewParser(Variant(lang), KeepComments(true))
				printer := NewPrinter()
				sources := []string{tc.source}
				for _, want := range tc.old {
					file, err := parser.Parse(newStrictReader(sources[len(sources)-1]), "")
					if msg, ok := strings.CutPrefix(want, "!"); ok {
						qt.Assert(t, qt.IsNotNil(err))
						qt.Check(t, qt.IsTrue(strings.Contains(err.Error(), msg)))
						break
					}
					qt.Assert(t, qt.IsNil(err))
					if tc.name == "continued parameter position" && len(sources) == 1 {
						param := file.Stmts[1].Cmd.(*CallExpr).Args[1].Parts[0].(*ParamExp)
						qt.Check(t, qt.Equals(param.Param.Pos(), NewPos(16, 2, 2)))
					}
					printed, err := strPrint(printer, file)
					qt.Assert(t, qt.IsNil(err))
					sources = append(sources, printed)
				}
				t.Run("shell", func(t *testing.T) {
					want := tc.want
					if lang == LangZsh && tc.wantZsh != "" {
						want = tc.wantZsh
					}
					if runtime.GOOS == "windows" && strings.Contains(tc.source, "\r") {
						t.Skip("Git Bash removes carriage returns while reading source")
					}
					dialect := lang
					if dialect == LangBats {
						dialect = LangBash
					}
					shell := externalShells[dialect]
					shell.require(t)
					for i, src := range sources {
						var args []string
						if shell.cmd == "zsh" {
							args = []string{"-f"}
						}
						cmd := exec.CommandContext(t.Context(), shell.cmd, args...)
						cmd.Stdin = strings.NewReader(src)
						got, err := cmd.Output()
						qt.Assert(t, qt.IsNil(err))
						expected := want
						if i > 0 {
							expected = tc.old[i-1]
						}
						qt.Check(t, qt.Equals(string(got), expected), qt.Commentf("format %d:\n%s", i, src))
					}
				})
			})
		}
	}
}
