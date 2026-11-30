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
		{"arithmetic continuation after dollar", printf + "$\\\n((1+2))\n", "<3>\n", langResolvedVariants, ""},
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
		{"continued command substitution", printf + "$(\\\n(printf first); printf second)\n", "<firstsecond>\n", langResolvedVariants &^ LangPOSIX, ""},
		{"continued command substitution after dollar", printf + "$\\\n(\\\n(printf first); printf second)\n", "<firstsecond>\n", langResolvedVariants &^ LangPOSIX, ""},
		{"continued command substitution separated closer", printf + "$(\\\n(printf first) )\n", "<first>\n", langResolvedVariants &^ LangPOSIX, ""},
		{"nested arithmetic after dollar continuation", printf + "$\\\n((1+(2*3)))\n", "<7>\n", langResolvedVariants, ""},
		{"nested continued expansions", printf + "$\\\n(($((1+2))+3))\n", "<6>\n", langResolvedVariants, ""},
		{"nested continued command substitution", printf + strings.Repeat("$(\\\n(a=", 8) + ":" + strings.Repeat("); printf 1)", 8) + "\n", "<1>\n", langBashLike, ""},
		{"continued command at configured nesting limit", deepSplitCommand(8), "<~~~~~~~~1second>\n", langResolvedVariants &^ LangPOSIX, ""},
		{"continued command with long assignment", deepSplitCommand(maxNesting + 1), "<" + strings.Repeat("~", maxNesting+1) + "1second>\n", langResolvedVariants &^ LangPOSIX, ""},
		{"quoted command with comment", printf + "\"$(\\\n(printf first # ))\n); printf second)\"\n", "<firstsecond>\n", langBashLike, ""},
		{"quoted parameter command with comment", "x=ok; " + printf + "\"${x:+$(\\\n(printf first # ))\n); printf second)}\"\n", "<firstsecond>\n", langBashLike, ""},
		{"Zsh command with quote in comment", printf + "$(\\\n(printf first # '\n); printf second)\n", "<firstsecond>\n", LangZsh, ""},
		{"Zsh command with balanced quoted parentheses", printf + "$(\\\n(printf \"a(b)\"; printf one); printf second)\n", "<a(b)onesecond>\n", LangZsh, ""},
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
		{"continued special length", continuedSpecialLength, "<1>\n", langResolvedVariants, ""},
		{"continued count with question operator", "set -- one two; " + printf + "\"${#\\\n?\\\nerror}\"\n", "<2>\n", langResolvedVariants &^ LangZsh, ""},
		{"continued background default", printf + "\"${!\\\n-A}\"\n", "<A>\n", langResolvedVariants, "<0>\n"},
		{"continued background default operand", printf + "\"${!\\\n-\\\nA}\"\n", "<A>\n", langResolvedVariants, "<0>\n"},
		{"Zsh continued double hash", "set -- 1 2; " + printf + "\"${\\\n##X}\"\n", "<2>\n", LangZsh, ""},
		{"continued width", "foo=x; " + printf + "\"${%\\\nfoo}\"\n", "<1>\n", LangMirBSDKorn, ""},
		{"continued existence", "foo=x; " + printf + "\"${+\\\nfoo}\"\n", "<1>\n", LangZsh, ""},
		{"continued Zsh option", "x=ab; " + printf + "\"${=\\\n=x}\"\n", "<ab>\n", LangZsh, ""},
		{"continued Zsh flags and length", "x=ab; " + printf + "\"${(u)\\\n#x}\"\n", "<2>\n", LangZsh, ""},
		{"continued name list", "foo=x; " + printf + "\"${!foo@\\\n}\"\n", "<foo>\n", langBashLike, ""},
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
				opts := []ParserOption{Variant(lang), KeepComments(true)}
				if tc.name == "continued command at configured nesting limit" {
					opts = append(opts, ParseNestingLimit(8))
				}
				parser := NewParser(opts...)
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
					case "continued command substitution", "continued command substitution after dollar", "continued command substitution separated closer",
						"continued command at configured nesting limit", "continued command with long assignment":
						_, command := file.Stmts[0].Cmd.(*CallExpr).Args[2].Parts[0].(*CmdSubst)
						qt.Check(t, qt.IsTrue(command))
					case "Zsh continued double hash":
						part := file.Stmts[1].Cmd.(*CallExpr).Args[2].Parts[0].(*DblQuoted).Parts[0].(*ParamExp)
						qt.Check(t, qt.IsNil(part.Param))
						qt.Assert(t, qt.IsNotNil(part.Exp))
						qt.Check(t, qt.Equals(part.Exp.Op, RemLargePrefix))
						qt.Check(t, qt.Equals(part.Exp.Word.Lit(), "X"))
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
					dir := t.TempDir()
					for i, src := range sources {
						if tc.name == "Bats parameter operand" {
							// Bash runs the test body as a function.
							src = strings.Replace(src, "@test \"operand\"", "test_operand()", 1) + "test_operand\n"
						}
						got, stderr, err := runEscapeEdgeShell(t, lang, dir, src)
						qt.Assert(t, qt.IsNil(err), qt.Commentf("format %d stderr: %s", i, stderr))
						qt.Check(t, qt.Equals(stderr, ""))
						qt.Check(t, qt.Equals(string(got), want), qt.Commentf("format %d:\n%s", i, src))
					}
				})
			})
		}
	}
}

func runEscapeEdgeShell(t *testing.T, lang LangVariant, dir, src string) ([]byte, string, error) {
	t.Helper()
	if lang == LangBats {
		lang = LangBash
	}
	shell := externalShells[lang]
	shell.require(t)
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
	return got, stderr.String(), err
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

// A continuation between the parentheses retains the base's command
// grammar. Parsing that spelling as arithmetic is tracked in sh-ast#125.
func TestParenthesisContinuationMatchesCommand(t *testing.T) {
	t.Parallel()
	for lang := range langResolvedVariants.bits() {
		t.Run(lang.String(), func(t *testing.T) {
			p := NewParser(Variant(lang), KeepComments(true))
			for _, tc := range []struct {
				prefix, rest string
			}{
				{"echo ", "1+2))"},
				{"echo ", "1+(2*3)))"},
				{"echo ", "$(\\\n(1+2))+3))"},
				{"echo ", "1)\\\n)"},
				{"echo ", "printf first))"},
				{"echo ", "printf first); printf second)"},
				{"echo ", "printf first) )"},
				{"echo ", "printf first # ))\n); printf second)"},
				{"echo ", "printf '))'); printf second)"},
				{"echo \"", "printf first # ' ))\n); printf second)\""},
				{"echo \"", "printf first # ))\n); printf second)\""},
				{"echo ", "printf \"a))\"; printf one); printf second)"},
				{"echo ", "printf 'a))'; printf one); printf second)"},
			} {
				// The single continuation already uses the base's command
				// grammar. A continuation directly after '$' must leave that
				// reading intact. See sh-ast#125.
				single := tc.prefix + "$(\\\n(" + tc.rest
				want, wantErr := p.Parse(newStrictReader(single), "")
				spaced, spacedErr := p.Parse(newStrictReader(tc.prefix+"$( ("+tc.rest), "")
				qt.Assert(t, qt.CmpEquals(wantErr, spacedErr, cmpOpt))
				if wantErr == nil {
					qt.Check(t, qt.CmpEquals(want, spaced, cmpOpt))
				}
				openers := []string{"$(\\\n("}
				if tc.prefix == "echo " || lang != LangZsh {
					// Zsh gives a continuation directly after a quoted
					// dollar literal semantics of its own.
					openers = append(openers, "$\\\n(\\\n(")
				}
				for _, opener := range openers {
					src := tc.prefix + opener + tc.rest
					msg := qt.Commentf("input: %q", src)
					got, gotErr := p.Parse(iotest.OneByteReader(newStrictReader(src)), "")
					qt.Assert(t, qt.CmpEquals(gotErr, wantErr, cmpOpt), msg)
					if wantErr == nil {
						qt.Check(t, qt.CmpEquals(got, want, cmpOpt), msg)
					}
				}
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

func TestContinuedOpenersWithShortReaders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		source     string
		arithmetic bool
	}{
		{"echo $\\\n((1+(2*3))) tail", true},
		{"echo $(\\\n(printf '))'); printf second) tail", false},
		{"echo $\\\n(($\\\n((1+2))+3)) tail", true},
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

func TestNestedContinuedCommandDepthLimit(t *testing.T) {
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

func TestNestedContinuedDefaultDepthLimit(t *testing.T) {
	t.Parallel()
	const depth = maxNesting/2 + 1
	// The continued command form uses the base parser's nesting limit.
	// Disambiguating it as arithmetic is tracked in sh-ast#125.
	for _, opener := range []string{"$((", "$(\\\n("} {
		src := "echo " + strings.Repeat(opener, depth) + "1" + strings.Repeat("))", depth)
		_, err := NewParser().Parse(newStrictReader(src), "")
		var parseErr ParseError
		qt.Assert(t, qt.ErrorAs(err, &parseErr))
		qt.Check(t, qt.Equals(parseErr.Text, "nesting is deeper than 10000 levels"))
	}
}

func TestContinuedInvalidArithmetic(t *testing.T) {
	t.Parallel()
	const continued = "printf '<%s>\\n' $\\\n((printf first))\n"
	compact := strings.ReplaceAll(continued, "\\\n", "")
	for lang := range langResolvedVariants.bits() {
		t.Run(lang.String(), func(t *testing.T) {
			p := NewParser(Variant(lang))
			_, err := p.Parse(newStrictReader(compact), "")
			var compactErr ParseError
			qt.Assert(t, qt.ErrorAs(err, &compactErr))
			_, err = p.Parse(iotest.OneByteReader(newStrictReader(continued)), "")
			var continuedErr ParseError
			qt.Assert(t, qt.ErrorAs(err, &continuedErr))
			qt.Check(t, qt.Equals(continuedErr.Text, compactErr.Text))
			qt.Check(t, qt.Equals(continuedErr.Incomplete, compactErr.Incomplete))
			t.Run("shell", func(t *testing.T) {
				dir := t.TempDir()
				for _, src := range []string{continued, compact} {
					got, stderr, err := runEscapeEdgeShell(t, lang, dir, src)
					var exitErr *exec.ExitError
					qt.Check(t, qt.ErrorAs(err, &exitErr))
					qt.Check(t, qt.HasLen(got, 0))
					qt.Check(t, qt.IsTrue(stderr != ""))
				}
			})
		})
	}
}

const continuedSpecialLength = "set -- one two; false; printf '<%s>\\n' \"${#\\\n?\\\n}\"\n"

func TestContinuedSpecialLength(t *testing.T) {
	t.Parallel()
	for lang := range langResolvedVariants.bits() {
		t.Run(lang.String(), func(t *testing.T) {
			p := NewParser(Variant(lang))
			compact := strings.ReplaceAll(continuedSpecialLength, "\\\n", "")
			want, err := p.Parse(newStrictReader(compact), "")
			qt.Assert(t, qt.IsNil(err))
			got, err := p.Parse(iotest.OneByteReader(newStrictReader(continuedSpecialLength)), "")
			qt.Assert(t, qt.IsNil(err))
			qt.Check(t, qt.CmpEquals(got, want, cmpOpt))
			pe := got.Stmts[2].Cmd.(*CallExpr).Args[2].Parts[0].(*DblQuoted).Parts[0].(*ParamExp)
			qt.Check(t, qt.IsTrue(pe.Length))
			qt.Check(t, qt.Equals(pe.Param.Value, "?"))
			qt.Check(t, qt.Equals(pe.Param.Pos(), NewPos(uint(strings.IndexByte(continuedSpecialLength, '?')), 2, 1)))
			qt.Check(t, qt.Equals(pe.Param.End(), posAddCol(pe.Param.Pos(), 1)))
		})
	}
}

func deepSplitCommand(tildes int) string {
	return "printf '<%s>\\n' $(\\\n(a=" + strings.Repeat("~", tildes) +
		"1; printf %s \"$a\"); printf second)\n"
}

func TestContinuedCommandAtNestingLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		limit, tildes int
	}{
		{"configured", 8, 8},
		{"default", 0, maxNesting + 1},
	} {
		for lang := range langResolvedVariants.bits() {
			t.Run(tc.name+"/"+lang.String(), func(t *testing.T) {
				p := NewParser(Variant(lang), ParseNestingLimit(tc.limit))
				src := deepSplitCommand(tc.tildes)
				spaced := strings.Replace(src, "$(\\\n(", "$( (", 1)
				want, err := p.Parse(newStrictReader(spaced), "")
				qt.Assert(t, qt.IsNil(err))
				got, err := p.Parse(iotest.OneByteReader(newStrictReader(src)), "")
				qt.Assert(t, qt.IsNil(err))
				qt.Check(t, qt.CmpEquals(got, want, cmpOpt))
			})
		}
	}
}

func TestContinuedArithmeticOpeners(t *testing.T) {
	t.Parallel()
	for lang := range langResolvedVariants.bits() {
		t.Run(lang.String(), func(t *testing.T) {
			p := NewParser(Variant(lang))
			for _, tc := range []struct {
				opener, compact string
			}{
				{"$\\\n((", "$(("},
				{"$\\\n\\\n((", "$(("},
				// Keep the base command grammar when the parentheses are
				// separated. Arithmetic disambiguation is in sh-ast#125.
				{"$(\\\n(", "$( ("},
				{"$\\\n(\\\n(", "$( ("},
			} {
				want, err := p.Parse(newStrictReader("echo "+tc.compact+"1+2))"), "")
				qt.Assert(t, qt.IsNil(err))
				src := "echo " + tc.opener + "1+2))"
				f, err := p.Parse(iotest.OneByteReader(newStrictReader(src)), "")
				qt.Assert(t, qt.IsNil(err))
				qt.Check(t, qt.CmpEquals(f, want, cmpOpt))
				part := f.Stmts[0].Cmd.(*CallExpr).Args[1].Parts[0]
				qt.Check(t, qt.Equals(part.Pos(), NewPos(5, 1, 6)))
				qt.Check(t, qt.Equals(part.End().Offset(), uint(len(src))))
			}
		})
	}
}

func TestContinuedParameterDisambiguation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		compact        string
		langs          LangVariant
		invalidInShell bool
	}{
		{"!-A", langResolvedVariants, false},
		{"!-", langResolvedVariants, false},
		{"!foo", langBashLike | LangMirBSDKorn, false},
		{"!foo@", langBashLike, false},
		{"!foo*", langBashLike, false},
		{"##X", langResolvedVariants, false},
		{"##", langResolvedVariants, false},
		{"%foo", LangMirBSDKorn, false},
		{"+foo", LangZsh, false},
		{"(u)#x", LangZsh, false},
		{"==x", LangZsh, false},
		{"==", LangZsh, false},
		{"^^x", LangZsh, false},
		{"~~x", LangZsh, false},
		{"~", 0, false},
		{"-,,", 0, true},
		{"-^", 0, true},
		{"?,,", 0, true},
		{"#,,", 0, true},
	} {
		for lang := range langResolvedVariants.bits() {
			t.Run(tc.compact+"/"+lang.String(), func(t *testing.T) {
				p := NewParser(Variant(lang))
				source := func(exp string) string {
					return "printf '<%s>\\n' \"${" + exp + "}\"\n"
				}
				compact := source(tc.compact)
				want, wantErr := p.Parse(newStrictReader(compact), "")
				qt.Assert(t, qt.Equals(wantErr == nil, lang.in(tc.langs)), qt.Commentf("%v", wantErr))
				for i := 0; i <= len(tc.compact); i++ {
					src := source(tc.compact[:i] + "\\\n" + tc.compact[i:])
					got, err := p.Parse(iotest.OneByteReader(newStrictReader(src)), "")
					msg := qt.Commentf("input: %q", src)
					qt.Assert(t, qt.CmpEquals(err, wantErr, cmpOpt), msg)
					if err == nil {
						qt.Check(t, qt.CmpEquals(got, want, cmpOpt), msg)
					}
				}
				if tc.invalidInShell {
					t.Run("shell", func(t *testing.T) {
						dir := t.TempDir()
						for _, src := range []string{compact, source(tc.compact[:1] + "\\\n" + tc.compact[1:])} {
							got, stderr, err := runEscapeEdgeShell(t, lang, dir, src)
							var exitErr *exec.ExitError
							qt.Check(t, qt.ErrorAs(err, &exitErr))
							qt.Check(t, qt.HasLen(got, 0))
							qt.Check(t, qt.IsTrue(stderr != ""))
						}
					})
				}
			})
		}
	}
}

func TestContinuedHashParameterOperators(t *testing.T) {
	t.Parallel()
	const command = "unset X; set -- 1 2; printf '<%s>\\n' "
	for _, tc := range []struct {
		pattern          string
		want             [3]string
		zshRejectsSingle bool
	}{
		{"X", [3]string{"0", "2", "2"}, false},
		{"-A", [3]string{"2", "2", "2"}, true},
		{"?failed", [3]string{"2", "2", "2"}, true},
		{"#X", [3]string{"2", "2", "2"}, false},
		{"", [3]string{"2", "1", "2"}, false},
		{"2", [3]string{"1", "", ""}, false},
	} {
		for i, prefix := range []string{"#", "##", "###"} {
			exp := prefix + tc.pattern
			for lang := range langResolvedVariants.bits() {
				t.Run(lang.String()+"/"+exp, func(t *testing.T) {
					parser := NewParser(Variant(lang))
					printer := NewPrinter()
					source := func(continuation string) string {
						return command + "\"${" + continuation + exp + "}\"\n"
					}
					compact, err := parser.Parse(newStrictReader(source("")), "")
					qt.Assert(t, qt.IsNil(err))
					if lang == LangZsh && i > 0 && exp != "##" {
						pe := compact.Stmts[2].Cmd.(*CallExpr).Args[2].Parts[0].(*DblQuoted).Parts[0].(*ParamExp)
						qt.Check(t, qt.IsNil(pe.Param))
						qt.Assert(t, qt.IsNotNil(pe.Exp))
						qt.Check(t, qt.Equals(pe.Exp.Op, RemLargePrefix))
						qt.Check(t, qt.Equals(pe.Exp.Word.Lit(), exp[2:]))
					}
					for _, continued := range []string{"", "\\\n"} {
						sources := []string{source(continued)}
						for pass := range 3 {
							f, err := parser.Parse(iotest.OneByteReader(newStrictReader(sources[pass])), "")
							msg := qt.Commentf("format %d: %q", pass, sources[pass])
							qt.Assert(t, qt.IsNil(err), msg)
							qt.Check(t, qt.CmpEquals(f, compact, cmpOpt), msg)
							if pass < 2 {
								printed, err := strPrint(printer, f)
								qt.Assert(t, qt.IsNil(err), msg)
								sources = append(sources, printed)
							}
						}
						qt.Check(t, qt.Equals(sources[2], sources[1]))
						t.Run("shell", func(t *testing.T) {
							dir := t.TempDir()
							for pass, src := range sources {
								got, stderr, err := runEscapeEdgeShell(t, lang, dir, src)
								msg := qt.Commentf("format %d: %q", pass, src)
								if lang == LangZsh && i == 0 && tc.zshRejectsSingle {
									var exitErr *exec.ExitError
									qt.Assert(t, qt.ErrorAs(err, &exitErr), msg)
									qt.Check(t, qt.Equals(exitErr.ExitCode(), 1), msg)
									qt.Check(t, qt.HasLen(got, 0), msg)
									qt.Check(t, qt.IsTrue(strings.Contains(stderr, "bad substitution")), msg)
								} else {
									qt.Assert(t, qt.IsNil(err), qt.Commentf("format %d: %s", pass, stderr))
									qt.Check(t, qt.Equals(stderr, ""), msg)
									qt.Check(t, qt.Equals(string(got), "<"+tc.want[i]+">\n"), msg)
								}
							}
						})
					}
				})
			}
		}
	}
}
