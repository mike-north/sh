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
	"unicode/utf8"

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
		{"continued arithmetic opener", printf + "$(\\\n(1+2))\n", "<3>\n", langResolvedVariants, ""},
		{"continued arithmetic inequality", printf + "$(\\\n(1 !\\\n= 2))\n", "<1>\n", langResolvedVariants, ""},
		{"compact command fallback", printf + "\"$((\\\nprintf first); printf second)\"\n", "<firstsecond>\n", langResolvedVariants &^ LangPOSIX, "<first; printf second)>\n"},
		{"spaced compact closer", "foo() { printf foo; }; echo $((foo) )\n", "foo\n", langResolvedVariants &^ LangPOSIX, ""},
		{"two compact subshells", "echo $((echo a); (echo b))\n", "a b\n", langResolvedVariants &^ LangPOSIX, ""},
		{"split command fallback", printf + "\"$(\\\n(\\\nprintf first); printf second)\"\n", "<firstsecond>\n", langResolvedVariants &^ LangPOSIX, "<first; printf second)>\n"},
		{"compact command with comment", printf + "\"$((printf first # ))\n); printf second)\"\n", "<firstsecond>\n", langBashLike, ""},
		{"split adjacent command with comment", printf + "\"$(\\\n(printf first # )\n));\"\n", "<first;>\n", langBashLike, ""},
		{"split command with continued argument", printf + "$((printf fir\\\nst) )\n", "<first>\n", langBashLike | LangMirBSDKorn, ""},
		{"Zsh command at adjacent closers", printf + "$((printf %s '('))\n", "<(>\n", LangZsh, ""},
		{"Zsh backquoted command at adjacent closers", printf + "$(\\\n(printf %s `printf ')'`));\n", "<)>\n", LangZsh, ""},
		{"Zsh command split closer", "one() { printf one; }; " + printf + "$((one)\\\n)\n", "<one>\n", LangZsh, ""},
		{"Zsh heredoc split closer", "cat <<EOF\n$((1)\\\n)\nEOF\n", "1\n", LangZsh, ""},
		{"continued arithmetic closer", printf + "\"$((1)\\\n)tail\"\n", "<1tail>\n", langResolvedVariants &^ LangZsh, ""},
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
		{"quoted substitution operand", "x=ok; " + printf + "\"${x:+$\\\n(printf fine)}\"\n", "<fine>\n", langResolvedVariants &^ LangZsh, "<$(printf fine)>\n"},
		{"quoted brace operand", "x=ok; " + printf + "\"${x:+$\\\n{x}}\"\n", "<ok>\n", langResolvedVariants &^ LangZsh, "<{x}>\n"},
		{"unquoted substitution operand", "x=ok; " + printf + "${x:+$\\\n(printf fine)}\n", "<fine>\n", langResolvedVariants, ""},
		{"split slice", "x=ok; if :; then\n    " + printf + "\"$\\\n{x:0:2}\"\nfi\n", "<ok>\n", langResolvedVariants &^ LangPOSIX, "<{x:0:2}>\n"},
		{"split length prefix", "x=abc; " + printf + "\"${#\\\nx}\"\n", "<3>\n", langResolvedVariants &^ LangZsh, ""},
		{"continued argument count", "set -- 1 2; " + printf + "\"${#\\\n}\"\n", "<2>\n", langResolvedVariants &^ LangZsh, ""},
		{"continued hash with default", "set -- 1 2; " + printf + "\"${#\\\n-fallback}\"\n", "<2>\n", langResolvedVariants &^ LangZsh, ""},
		{"continued special length", continuedSpecialLength, "<1>\n", langResolvedVariants &^ LangZsh, ""},
		{"continued count with question operator", "set -- one two; " + printf + "\"${#\\\n?\\\nerror}\"\n", "<2>\n", langResolvedVariants &^ LangZsh, ""},
		{"continued background default", printf + "\"${!\\\n-A}\"\n", "<A>\n", langResolvedVariants &^ LangZsh, "<0>\n"},
		{"continued background default operand", printf + "\"${!\\\n-\\\nA}\"\n", "<A>\n", langResolvedVariants &^ LangZsh, "<0>\n"},
		{"continued width", "foo=x; " + printf + "\"${%\\\nfoo}\"\n", "<1>\n", LangMirBSDKorn, ""},
		{"continued existence", "foo=x; " + printf + "\"${+\\\nfoo}\"\n", "<1>\n", LangZsh, ""},
		{"continued name list", "foo=x; " + printf + "\"${!foo@\\\n}\"\n", "<foo>\n", langBashLike, ""},
		{"special parameter end", "false\n" + printf + "\"${?\\\n}\"\n", "<1>\n", langResolvedVariants &^ LangZsh, ""},
		{"CR after backslash pair", printf + "a\\\\\r\necho next\n", "<a\\\r>\nnext\n", langResolvedVariants, ""},
		{"escaped CR in delimiter", "cat <<EOF\\\r\nbody\nEOF\r\n", "body\n", langResolvedVariants, ""},
		{"quoted CR in delimiter", "cat <<'EOF\r'\nbody\nEOF\r\n", "body\n", langResolvedVariants, ""},
		{"split parameter operator", "unset x; " + printf + "\"${x:\\\n-1}\"\n", "<1>\n", langResolvedVariants &^ LangZsh, ""},
		{"continued arithmetic default", "x=23; " + printf + "$((${x:\\\n-1}+1))\n", "<24>\n", langResolvedVariants &^ LangZsh, ""},
		{"continued parameter prefix", "x=abc; " + printf + "\"${\\\n#x}\"\n", "<3>\n", langResolvedVariants &^ LangZsh, ""},
		{"continued parameter position", "x=ok; echo $\\\n{\\\nx}\n", "ok\n", langResolvedVariants, ""},
		{"bare CR within word", printf + "p/a\r/q\n", "<p/a\r/q>\n", langResolvedVariants, ""},
		{"bare CR words", printf + "a\rb \r \r#c \\\r x\r# d\n", "<a\rb>\n<\r>\n<\r#c>\n<\r>\n<x\r#>\n<d>\n", langResolvedVariants, ""},
		{"bare CR ends word before newline", printf + "a\r;\n" + printf + "\r\\\n\n", "<a\r>\n<\r>\n", langResolvedVariants, ""},
		{"bare CR ends word before comment", printf + "a\r # c\n", "<a\r>\n", langResolvedVariants, ""},
		{"bare CR after backslashes", printf + "a\\\\\r; " + printf + "b\\\\\\\r;\n", "<a\\\r>\n<b\\\r>\n", langResolvedVariants, ""},
		{"bare CR after expansions", "x=1; " + printf + "$x\ry 'q'\r \"d\"\r $(echo c)\r;\n", "<1\ry>\n<q\r>\n<d\r>\n<c\r>\n", langResolvedVariants, ""},
		{"bare CR in assignment", "a=b\r; " + printf + "\"$a\"\n", "<b\r>\n", langResolvedVariants, ""},
		{"bare CR in parameter operand", printf + "\"${x:-a\rb\r}\" ${x:-c\rd\r}\n", "<a\rb\r>\n<c\rd\r>\n", langResolvedVariants, ""},
		{"bare CR in case pattern", "case a\r in a) echo no;; b|a\r) echo yes;; esac\n", "yes\n", langResolvedVariants, ""},
		{"bare CR in for list", "for i in a\r; do " + printf + "\"$i\"; done\n", "<a\r>\n", langResolvedVariants, ""},
		{"bare CR in redirect", "echo ok >f\r; cat <\"f\r\"\n", "ok\n", langResolvedVariants, ""},
		{"bare CR in substitutions", printf + "$(echo a\r) `echo b\r`\n", "<a\r>\n<b\r>\n", langResolvedVariants, ""},
		{"bare CR in array", "x=(a\r \r b\r); " + printf + "\"${x[@]}\"\n", "<a\r>\n<\r>\n<b\r>\n", langResolvedVariants &^ LangPOSIX, ""},
		{"bare CR in test", "[[ \"a\r\" == a\r ]] && echo yes\n", "yes\n", langResolvedVariants &^ LangPOSIX, ""},
		{"bare CR in regular expression", "[[ \"a\rb\" =~ a\rb ]] && echo yes\n", "yes\n", langBashLike | LangZsh, ""},
		{"bare CR in function name", "f\r() { echo yes; }; f\r;\n", "yes\n", langResolvedVariants &^ LangPOSIX, ""},
		{"Unicode names", "α=(a b c); " + printf + "$α \"$α\" $α[2] $#α ${#α} $+α ${α[3]}\n", "<a>\n<b>\n<c>\n<a b c>\n<b>\n<3>\n<3>\n<1>\n<c>\n", LangZsh, ""},
		{"Unicode name flags", "α=x; " + printf + "$=α $==α $~α $^α ${=α} ${(U)α} ${+α} ${+β} ${α:-d} ${α/x/y}\n", "<x>\n<x>\n<x>\n<x>\n<x>\n<X>\n<1>\n<0>\n<x>\n<y>\n", LangZsh, ""},
		{"Unicode name extent", "a=1 aé=2 日本=3; " + printf + "$aé ${a}é $日本。 ${日本}語 $1é\n", "<2>\n<1é>\n<3。>\n<3語>\n<é>\n", LangZsh, ""},
		{"runes outside Unicode names", printf + "$€ \"$😀 $· $“\"\n", "<$€>\n<$😀 $· $“>\n", LangZsh, ""},
		{"Unicode digit starts name", "٣=x; " + printf + "$٣\n", "<x>\n", LangZsh, ""},
		{"Unicode names in arithmetic", "α=1; ((α++)); " + printf + "$((α + 1)) $(($α * (β = 3)))\n", "<3>\n<6>\n", LangZsh, ""},
		{"Unicode names in declarations", "α+=x; typeset β=4 γ; δ[2]=5; for ε in 1 2; do " + printf + "$ε; done; " + printf + "$α $β $δ[2]\n", "<1>\n<2>\n<x>\n<4>\n<5>\n", LangZsh, ""},
		{"Unicode names in redirect", "echo no {α}>/dev/null; " + printf + "$+α\n", "no\n<1>\n", LangZsh, ""},
		{"Unicode names in heredoc", "α=x\ncat <<EOF\n$α ${α}\nEOF\n", "x x\n", LangZsh, ""},
		{"literal Unicode after dollar", printf + "$α ${a}é\n", "<$α>\n<é>\n", langResolvedVariants &^ LangZsh, ""},
	} {
		for lang := range tc.langs.bits() {
			t.Run(tc.name+"/"+lang.String(), func(t *testing.T) {
				t.Parallel()
				opts := []ParserOption{Variant(lang), KeepComments(true)}
				if tc.name == "continued command at configured nesting limit" {
					opts = append(opts, ParseNestingLimit(8))
				}
				parser := NewParser(opts...)
				printer := NewPrinter(printerVariant(lang))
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
					usesLiteralCR := strings.Contains(want, "\r") || strings.HasPrefix(tc.name, "bare CR") ||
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

// RunZshContinuationOracle lets the external AST test reuse the shell setup.
func RunZshContinuationOracle(t *testing.T, dir, src string) ([]byte, string, error) {
	t.Helper()
	return runEscapeEdgeShell(t, LangZsh, dir, src)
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
		if strings.ContainsFunc(src, func(r rune) bool { return r >= utf8.RuneSelf }) {
			// Zsh asks the locale which runes can be in a name.
			locale := "C.UTF-8"
			if runtime.GOOS == "darwin" {
				locale = "en_US.UTF-8"
			}
			cmd.Env = append(cmd.Env, "LC_ALL="+locale)
		}
	}
	cmd.Stdin = strings.NewReader(src)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	got, err := cmd.Output()
	return got, stderr.String(), err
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

func TestParenthesisContinuationMatchesCompact(t *testing.T) {
	t.Parallel()
	for lang := range langResolvedVariants.bits() {
		t.Run(lang.String(), func(t *testing.T) {
			p := NewParser(Variant(lang), KeepComments(true))
			for _, tc := range []struct {
				prefix, rest string
			}{
				{"echo ", "1+2))"},
				{"echo ", "1 !\\\n= 2))"},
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
				{"echo ", "cat <<'EOF'\n))\nEOF\n); printf second)"},
				{"echo ", "printf '%s' `printf ')'`); printf second)"},
			} {
				compact := tc.prefix + "$((" + tc.rest
				want, wantErr := p.Parse(newStrictReader(compact), "")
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
					qt.Assert(t, qt.Equals(gotErr == nil, wantErr == nil), msg)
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
	for lang := range (langResolvedVariants &^ LangZsh).bits() {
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
		for lang := range (langResolvedVariants &^ LangPOSIX).bits() {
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
				{"$(\\\n(", "$(("},
				{"$\\\n(\\\n(", "$(("},
			} {
				if lang == LangZsh && tc.opener == "$\\\n\\\n((" {
					// Zsh's continued dollar uses a command group instead.
					// See TestDollarBeforeZshParens.
					continue
				}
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
		// Zsh uses the base grammar for braced parameters. Its corresponding
		// sources are checked by TestZshParameterContinuation.
		for lang := range (langResolvedVariants &^ LangZsh).bits() {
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
		pattern string
		want    [3]string
	}{
		{"X", [3]string{"0", "2", "2"}},
		{"-A", [3]string{"2", "2", "2"}},
		{"?failed", [3]string{"2", "2", "2"}},
		{"#X", [3]string{"2", "2", "2"}},
		{"", [3]string{"2", "1", "2"}},
		{"2", [3]string{"1", "", ""}},
	} {
		for i, prefix := range []string{"#", "##", "###"} {
			exp := prefix + tc.pattern
			for lang := range (langResolvedVariants &^ LangZsh).bits() {
				t.Run(lang.String()+"/"+exp, func(t *testing.T) {
					parser := NewParser(Variant(lang))
					printer := NewPrinter(printerVariant(lang))
					source := func(continuation string) string {
						return command + "\"${" + continuation + exp + "}\"\n"
					}
					compact, err := parser.Parse(newStrictReader(source("")), "")
					qt.Assert(t, qt.IsNil(err))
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
								qt.Assert(t, qt.IsNil(err), qt.Commentf("format %d: %s", pass, stderr))
								qt.Check(t, qt.Equals(stderr, ""), msg)
								qt.Check(t, qt.Equals(string(got), "<"+tc.want[i]+">\n"), msg)
							}
						})
					}
				})
			}
		}
	}
}
