package syntax

import (
	"bytes"
	"io"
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
		{"nested continued expansions", printf + "$(\\\n($(\\\n(1+2))+3))\n", "<6>\n", langResolvedVariants, ""},
		{"nested split command fallback", printf + strings.Repeat("$(\\\n(a=", 8) + ":" + strings.Repeat("); printf 1)", 8) + "\n", "<1>\n", langBashLike, ""},
		{"quoted command with comment", printf + "\"$(\\\n(printf first # ))\n); printf second)\"\n", "<firstsecond>\n", langBashLike, ""},
		{"bracket after empty quote in delimiter", "cat <<''$[1]\nbody\n$[1]\n", "body\n", langResolvedVariants, ""},
		{"split bracket after empty quote in delimiter", "cat <<''$\\\n[1]\nbody\n$[1]\n", "body\n", langResolvedVariants, ""},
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
		{"continued arithmetic default", "x=23; " + printf + "$((${x:\\\n-1}+1))\n", "<24>\n", langResolvedVariants, ""},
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
					case "quoted command with comment":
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
				"printf '<%s>\\n' \"$((\\\nprintf first); printf second)\"",
				"printf '<%s>\\n' $((printf one # ' ))\n); printf two)",
				"printf '<%s>\\n' \"$((printf first # ))\n); printf second)\"",
			} {
				_, err := parser.Parse(newStrictReader(src), "")
				qt.Check(t, qt.IsNotNil(err))
			}
		})
	}
}

func TestContinuedPartlyQuotedBracketDelimiter(t *testing.T) {
	t.Parallel()
	for lang := range langBashLike.bits() {
		t.Run(lang.String(), func(t *testing.T) {
			var compact *File
			for _, word := range []string{"$[1]", "$\\\n[1]"} {
				src := "cat <<''" + word + "\nbody\n$[1]\n"
				file, err := NewParser(Variant(lang)).Parse(newStrictReader(src), "")
				qt.Assert(t, qt.IsNil(err))
				if compact == nil {
					compact = file
					continue
				}
				qt.Check(t, qt.CmpEquals(file, compact, cmpOpt))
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
			} {
				// Bash accepts a split arithmetic closer. We keep the base
				// parse error because recording its span would change the AST API.
				_, err := parser.Parse(newStrictReader(src), "")
				qt.Assert(t, qt.IsNotNil(err))
				qt.Check(t, qt.IsTrue(strings.Contains(err.Error(), "without matching")))
			}
		})
	}
}

func TestSplitArithmeticFallbackMatchesBase(t *testing.T) {
	t.Parallel()
	for lang := range langResolvedVariants.bits() {
		t.Run(lang.String(), func(t *testing.T) {
			p := NewParser(Variant(lang), KeepComments(true))
			for _, rest := range []string{
				"printf first))",
				"printf first); printf second)",
				"printf first # ))\n); printf second)",
				"1)\\\n)",
			} {
				// A space forces a command substitution on the base.
				want, err := p.Parse(newStrictReader("echo $( ("+rest), "")
				qt.Assert(t, qt.IsNil(err))
				got, err := p.Parse(iotest.OneByteReader(newStrictReader("echo $(\\\n("+rest)), "")
				qt.Assert(t, qt.IsNil(err))
				qt.Check(t, qt.CmpEquals(got, want, cmpOpt))
			}
		})
	}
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
			for _, input := range []struct {
				source string
				reader func(io.Reader) io.Reader
			}{
				{tc.source, iotest.OneByteReader},
				{tc.source + "\n", iotest.DataErrReader},
			} {
				want, err := parser.Parse(newStrictReader(input.source), "")
				qt.Assert(t, qt.IsNil(err))
				got, err := parser.Parse(input.reader(newStrictReader(input.source)), "")
				qt.Assert(t, qt.IsNil(err))
				qt.Check(t, qt.CmpEquals(got, want, cmpopts.EquateComparable(Pos{})))
				args := got.Stmts[0].Cmd.(*CallExpr).Args
				_, arithmetic := args[1].Parts[0].(*ArithmExp)
				qt.Check(t, qt.Equals(arithmetic, tc.arithmetic))
				qt.Check(t, qt.Equals(args[2].Lit(), "tail"))
			}
		})
	}
}

func TestNestedSplitArithmeticDepthLimit(t *testing.T) {
	t.Parallel()
	const limit = 128
	parser := NewParser(ParseNestingLimit(limit), RecoverErrors(1000))
	src := "echo " + strings.Repeat("$(\\\n(", 256) + "1" + strings.Repeat("))", 256)
	file, err := parser.Parse(newStrictReader(src), "")
	var depthErr ParseDepthError
	qt.Assert(t, qt.ErrorAs(err, &depthErr))
	qt.Check(t, qt.Equals(depthErr, ParseDepthError{MaxDepth: limit, Depth: limit + 1}))
	qt.Check(t, qt.IsNil(file))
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
				if wantErr != nil {
					return // the split spelling can fall back to command syntax
				}
				got, gotErr := parser.Parse(iotest.OneByteReader(newStrictReader(split)), "")
				msg := qt.Commentf("compact input: %q", src)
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

const continuedInvalidArithmetic = "printf '<%s>\\n' $\\\n(\\\n(printf first))\n"

func TestContinuedInvalidArithmetic(t *testing.T) {
	t.Parallel()
	for lang := range langResolvedVariants.bits() {
		t.Run(lang.String(), func(t *testing.T) {
			p := NewParser(Variant(lang))
			f, err := p.Parse(newStrictReader(continuedInvalidArithmetic), "")
			// All four shells reject this arithmetic expression.
			qt.Assert(t, qt.IsNil(err))
			_, command := f.Stmts[0].Cmd.(*CallExpr).Args[2].Parts[0].(*CmdSubst)
			qt.Check(t, qt.IsTrue(command))
		})
	}
}

const continuedSpecialLength = "set -- one two; false; printf '<%s>\\n' \"${#\\\n?\\\n}\"\n"

func TestContinuedSpecialLength(t *testing.T) {
	t.Parallel()
	for lang := range langResolvedVariants.bits() {
		t.Run(lang.String(), func(t *testing.T) {
			p := NewParser(Variant(lang))
			f, err := p.Parse(iotest.OneByteReader(newStrictReader(continuedSpecialLength)), "")
			qt.Assert(t, qt.IsNil(err))
			pe := f.Stmts[2].Cmd.(*CallExpr).Args[2].Parts[0].(*DblQuoted).Parts[0].(*ParamExp)
			// The shells interpret this as the length of the exit status.
			qt.Check(t, qt.IsFalse(pe.Length))
			qt.Check(t, qt.Equals(pe.Param.Value, "#"))
		})
	}
}

func deepSplitCommand(tildes int) string {
	return "printf '<%s>\\n' $(\\\n(a=" + strings.Repeat("~", tildes) +
		"1; printf %s \"$a\"); printf second)\n"
}

func TestSplitCommandDepthLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		limit, tildes int
	}{
		{"configured", 8, 8},
		{"default", 0, maxNesting + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := NewParser(ParseNestingLimit(tc.limit))
			_, err := p.Parse(newStrictReader(deepSplitCommand(tc.tildes)), "")
			// Bash treats the tildes as one assignment value.
			qt.Check(t, qt.IsNotNil(err))
		})
	}
}
