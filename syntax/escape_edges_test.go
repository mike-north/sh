package syntax

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/go-quicktest/qt"
	"github.com/google/go-cmp/cmp/cmpopts"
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
		{"comment before command", "echo A # x\\\r\necho B\n", "A\nB\n", langResolvedVariants, ""},
		{"comment before heredoc", "cat <<EOF # x\\\r\nbody\nEOF\n", "body\n", langResolvedVariants, ""},
		{"quoted command", "x=ok; " + printf + "\"$\\\n(printf fine)\"\n", "<fine>\n", langResolvedVariants, "<$(printf fine)>\n"},
		{"quoted arithmetic", printf + "\"$\\\n((1+2))\"\n", "<3>\n", langResolvedVariants, "<$((1+2))>\n"},
		{"quoted braces", "x=ok; " + printf + "\"$\\\n{x}\"\n", "<ok>\n", langResolvedVariants, "<{x}>\n"},
		{"Zsh quoted brackets", printf + "\"$\\\n[1+2]\"\n", "<$[1+2]>\n", LangZsh, ""},
		{"Zsh heredoc expansion", "x=ok; cat <<EOF\n$\\\n(printf fine)\n$\\\n{x}\nEOF\n", "fine\nok\n", LangZsh, ""},
		{"quoted heredoc delimiter", "cat <<\"$\\\n{x}\"\nbody\n${x}\n", "body\n", langResolvedVariants, ""},
		{"bracket heredoc delimiter", "cat <<\"$\\\n[x]\"\nbody\n$[x]\n", "body\n", langResolvedVariants, ""},
		{"parenthesis heredoc delimiter", "cat <<\"$\\\n(x)\"\nbody\n$(x)\n", "body\n", langResolvedVariants, ""},
		{"split command fallback", printf + "$(\\\n(printf first); printf second)\n", "<firstsecond>\n", langResolvedVariants &^ LangPOSIX, ""},
		{"split command fallback after dollar", printf + "$\\\n(\\\n(printf first); printf second)\n", "<firstsecond>\n", langResolvedVariants &^ LangPOSIX, ""},
		{"split command fallback separated closer", printf + "$(\\\n(printf first) )\n", "<first>\n", langResolvedVariants &^ LangPOSIX, ""},
		{"split nested arithmetic", printf + "$(\\\n(1+(2*3)))\n", "<7>\n", langResolvedVariants, ""},
		{"quoted command with comment", printf + "\"$(\\\n(printf first # ))\n); printf second)\"\n", "<firstsecond>\n", langBashLike, ""},
		{"compact quoted command with comment", printf + "\"$((printf first # ))\n); printf second)\"\n", "<firstsecond>\n", langBashLike, ""},
		{"Zsh bracket after empty quote in delimiter", "cat <<''$[1]\nbody\n$[1]\n", "body\n", LangZsh, ""},
		{"Zsh split bracket after empty quote in delimiter", "cat <<''$\\\n[1]\nbody\n$[1]\n", "body\n", LangZsh, ""},
		{"Zsh heredoc bracket arithmetic", "cat <<EOF\n$\\\n[1+2]\nEOF\n", "3\n", LangBash | LangBats | LangZsh, ""},
		{"Zsh unquoted bracket arithmetic", printf + "$\\\n[1+2]\n", "<3>\n", LangBash | LangBats | LangZsh, ""},
		{"quoted substitution operand", "x=ok; " + printf + "\"${x:+$\\\n(printf fine)}\"\n", "<fine>\n", langResolvedVariants, "<$(printf fine)>\n"},
		{"quoted brace operand", "x=ok; " + printf + "\"${x:+$\\\n{x}}\"\n", "<ok>\n", langResolvedVariants, "<{x}>\n"},
		{"unquoted substitution operand", "x=ok; " + printf + "${x:+$\\\n(printf fine)}\n", "<fine>\n", langResolvedVariants, ""},
		{"split slice", "x=ok; if :; then\n    " + printf + "\"$\\\n{x:0:2}\"\nfi\n", "<ok>\n", langResolvedVariants &^ LangPOSIX, "<{x:0:2}>\n"},
		{"split length prefix", "x=abc; " + printf + "\"${#\\\nx}\"\n", "<3>\n", langResolvedVariants, ""},
		{"continued argument count", "set -- 1 2; " + printf + "\"${#\\\n}\"\n", "<2>\n", langResolvedVariants, ""},
		{"continued hash with default", "set -- 1 2; " + printf + "\"${#\\\n-fallback}\"\n", "<2>\n", langResolvedVariants &^ LangZsh, ""},
		{"special parameter end", "false\n" + printf + "\"${?\\\n}\"\n", "<1>\n", langResolvedVariants, ""},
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
					case "quoted command with comment", "compact quoted command with comment":
						quoted := file.Stmts[0].Cmd.(*CallExpr).Args[2].Parts[0].(*DblQuoted)
						_, command := quoted.Parts[0].(*CmdSubst)
						qt.Check(t, qt.IsTrue(command))
					case "split command fallback", "split command fallback after dollar", "split command fallback separated closer":
						_, command := file.Stmts[0].Cmd.(*CallExpr).Args[2].Parts[0].(*CmdSubst)
						qt.Check(t, qt.IsTrue(command))
					case "special parameter end":
						param := file.Stmts[1].Cmd.(*CallExpr).Args[2].Parts[0].(*DblQuoted).Parts[0].(*ParamExp)
						qt.Check(t, qt.Equals(param.Param.End(), posAddCol(param.Param.Pos(), 1)))
						if pass == 0 {
							qt.Check(t, qt.Equals(param.Param.End(), NewPos(26, 2, 21)))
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

// Keep these cases separate from the shell round trips. The compact
// parser intentionally keeps its original arithmetic-only behavior.
func TestCompactArithmeticCompatibility(t *testing.T) {
	t.Parallel()
	for lang := range langResolvedVariants.bits() {
		t.Run(lang.String(), func(t *testing.T) {
			parser := NewParser(Variant(lang), KeepComments(true))
			for _, src := range []string{
				"printf '<%s>\\n' \"$((\nprintf first); printf second)\"",
				"printf '<%s>\\n' $((printf one # ' ))\n); printf two)",
			} {
				_, err := parser.Parse(newStrictReader(src), "")
				// The current lookahead accepts these as command substitutions
				// outside POSIX mode, even when the shell diagnoses an error.
				qt.Check(t, qt.Equals(err != nil, lang == LangPOSIX))
			}
		})
	}
}

func TestContinuedPartlyQuotedBracketDelimiter(t *testing.T) {
	t.Parallel()
	for lang := range langBashLike.bits() {
		t.Run(lang.String(), func(t *testing.T) {
			for _, word := range []string{"$[1]", "$\\\n[1]"} {
				src := "cat <<''" + word + "\nbody\n$[1]\n"
				_, err := NewParser(Variant(lang)).Parse(newStrictReader(src), "")
				// Bash accepts both spellings and prints body.
				qt.Assert(t, qt.IsNotNil(err))
				qt.Check(t, qt.IsTrue(strings.Contains(err.Error(), "expansions not allowed")))
			}
		})
	}
}

func TestSplitArithmeticParseErrors(t *testing.T) {
	t.Parallel()
	for lang := range langResolvedVariants.bits() {
		t.Run(lang.String(), func(t *testing.T) {
			parser := NewParser(Variant(lang))
			for _, src := range []string{
				"echo $((1)\\\n)",
				"echo $\\\n((1)\\\n)",
				"echo $(\\\n(1)\\\n)",
			} {
				// Bash accepts a split arithmetic closer. We keep the base
				// parse error because recording its span would change the AST API.
				_, err := parser.Parse(newStrictReader(src), "")
				qt.Assert(t, qt.IsNotNil(err))
				qt.Check(t, qt.IsTrue(strings.Contains(err.Error(), "without matching")))
			}
			// A matching pair selects arithmetic even if the contents are
			// invalid as arithmetic but valid as a subshell command.
			_, err := parser.Parse(newStrictReader("echo $(\\\n(printf first))"), "")
			qt.Assert(t, qt.IsNotNil(err))
			qt.Check(t, qt.IsTrue(strings.Contains(err.Error(), "arithmetic operator")))
			if !lang.in(langBashLike) {
				// These shells read the closing pair in the comment as
				// part of an invalid arithmetic expansion.
				const compact = "printf '%s' \"$((printf first # ))\n); printf second)\""
				for _, src := range []string{compact, strings.ReplaceAll(compact, "$((", "$(\\\n(")} {
					_, err := parser.Parse(newStrictReader(src), "")
					qt.Assert(t, qt.IsNotNil(err))
					qt.Check(t, qt.IsTrue(strings.Contains(err.Error(), "arithmetic operator")))
				}
			}
		})
	}
	// Dash requires an arithmetic closer for this spelling.
	_, err := NewParser(Variant(LangPOSIX)).Parse(strings.NewReader("echo $(\\\n(printf first); printf second)"), "")
	qt.Check(t, qt.IsNotNil(err))
}

func TestZshUnquotedBracketDelimiterBaseError(t *testing.T) {
	t.Parallel()
	p := NewParser(Variant(LangZsh))
	for _, word := range []string{"$[1]", "$\\\n[1]"} {
		_, err := p.Parse(newStrictReader("cat <<"+word+"\nbody\n$[1]\n"), "")
		// The base lexer accepts the delimiter word, but its unquoted
		// body scanner does not match a closing line starting with '$'.
		qt.Assert(t, qt.IsNotNil(err))
		qt.Check(t, qt.IsTrue(strings.Contains(err.Error(), "unclosed here-document")))
	}
}

func TestSplitArithmeticLookaheadReader(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		source     string
		arithmetic bool
	}{
		{"echo $(\\\n(1+(2*3))) tail", true},
		{"echo $(\\\n(printf '))'); printf second) tail", false},
		{"echo $(\\\n($(\\\n(1+2))+3)) tail", true},
	} {
		t.Run(tc.source, func(t *testing.T) {
			parser := NewParser()
			want, err := parser.Parse(newStrictReader(tc.source), "")
			qt.Assert(t, qt.IsNil(err))
			got, err := parser.Parse(iotest.OneByteReader(newStrictReader(tc.source)), "")
			qt.Assert(t, qt.IsNil(err))
			qt.Check(t, qt.CmpEquals(got, want, cmpopts.EquateComparable(Pos{})))
			args := got.Stmts[0].Cmd.(*CallExpr).Args
			_, arithmetic := args[1].Parts[0].(*ArithmExp)
			qt.Check(t, qt.Equals(arithmetic, tc.arithmetic))
			qt.Check(t, qt.Equals(args[2].Lit(), "tail"))
		})
	}
}

func TestSplitArithmeticOpenersMatchCompactSuite(t *testing.T) {
	t.Parallel()
	for lang := range langResolvedVariants.bits() {
		t.Run(lang.String(), func(t *testing.T) {
			t.Parallel()
			parser := NewParser(Variant(lang), KeepComments(true))
			check := func(src string) {
				t.Helper()
				split := strings.ReplaceAll(src, "$((", "$(\\\n(")
				if src == split {
					return
				}
				want, wantErr := parser.Parse(newStrictReader(src), "")
				got, gotErr := parser.Parse(iotest.OneByteReader(newStrictReader(split)), "")
				msg := qt.Commentf("compact input: %q", src)
				if wantErr != nil {
					qt.Assert(t, qt.IsNotNil(gotErr), msg)
					qt.Check(t, qt.CmpEquals(gotErr, wantErr, cmpOpt), msg)
					return
				}
				qt.Assert(t, qt.IsNil(gotErr), msg)
				qt.Check(t, qt.CmpEquals(got, want, cmpOpt), msg)
			}
			for _, fixtures := range [][]fileTestCase{fileTests, fileTestsNoPrint, fileTestsKeepComments} {
				for _, tc := range fixtures {
					for _, src := range tc.inputs {
						check(src)
					}
				}
			}
			for _, tc := range errorCases {
				check(tc.in)
			}
			for _, tc := range printTests {
				check(tc.in)
				check(tc.want)
			}
		})
	}
}
