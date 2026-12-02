package syntax_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/go-quicktest/qt"

	"mvdan.cc/sh/v3/internal"
	"mvdan.cc/sh/v3/syntax"
	"mvdan.cc/sh/v3/syntax/typedjson"
)

func typeName(v any) string { return fmt.Sprintf("%T", v) }

const continued = "\\\n"

func parseContinuation(t *testing.T, lang syntax.LangVariant, source string) *syntax.File {
	t.Helper()
	parser := syntax.NewParser(syntax.Variant(lang), syntax.KeepComments(true))
	file, err := parser.Parse(iotest.OneByteReader(strings.NewReader(source)), "")
	qt.Assert(t, qt.IsNil(err))
	return file
}

func formatContinuation(t *testing.T, lang syntax.LangVariant, file *syntax.File) string {
	t.Helper()
	printer := syntax.NewPrinter()
	internal.SetPrinterVariant(printer, int(lang))
	var printed strings.Builder
	qt.Assert(t, qt.IsNil(printer.Print(&printed, file)))
	var tree bytes.Buffer
	qt.Assert(t, qt.IsNil(typedjson.Encode(&tree, file)))
	decoded, err := typedjson.Decode(&tree)
	qt.Assert(t, qt.IsNil(err))
	var afterJSON strings.Builder
	qt.Assert(t, qt.IsNil(printer.Print(&afterJSON, decoded)))
	qt.Check(t, qt.Equals(afterJSON.String(), printed.String()))
	return printed.String()
}

var continuationVariants = []syntax.LangVariant{
	syntax.LangBash, syntax.LangPOSIX, syntax.LangMirBSDKorn, syntax.LangBats, syntax.LangZsh,
}

func TestDollarBeforeZshParens(t *testing.T) {
	t.Parallel()
	for _, lang := range continuationVariants {
		t.Run(lang.String(), func(t *testing.T) {
			for _, count := range []int{1, 2, 3} {
				dollar := "$" + strings.Repeat(continued, count)
				for _, fixture := range []struct{ prefix, body string }{
					{"f ", "date"},
					{"set -- ", "1+2"},
				} {
					src := fixture.prefix + dollar + "((" + fixture.body + "))\n"
					file := parseContinuation(t, lang, src)
					call := file.Stmts[0].Cmd.(*syntax.CallExpr)
					part := call.Args[len(call.Args)-1].Parts[0]
					_, arithmetic := part.(*syntax.ArithmExp)
					wantArithm := lang != syntax.LangZsh || count == 1
					qt.Assert(t, qt.Equals(arithmetic, wantArithm))
					if !wantArithm {
						subst := part.(*syntax.CmdSubst)
						sub := subst.Stmts[0].Cmd.(*syntax.Subshell)
						qt.Check(t, qt.Equals(sub.Stmts[0].Cmd.(*syntax.CallExpr).Args[0].Lit(), fixture.body))
						qt.Check(t, qt.Equals(sub.Lparen.Offset(), uint(strings.Index(src, "((")+1)))
						printed := formatContinuation(t, lang, file)
						reparsed := parseContinuation(t, lang, printed)
						qt.Check(t, qt.Equals(formatContinuation(t, lang, reparsed), printed))
					}
					qt.Check(t, qt.Equals(part.Pos().Offset(), uint(len(fixture.prefix))))
					qt.Check(t, qt.Equals(part.End().Offset(), uint(len(src)-1)))
				}
				for _, opener := range []string{"(printf ok)", "{name}", "[1+2]", "name"} {
					file := parseContinuation(t, lang, "f "+dollar+opener+"\n")
					part := file.Stmts[0].Cmd.(*syntax.CallExpr).Args[1].Parts[0]
					switch opener[0] {
					case '(':
						qt.Check(t, qt.Equals(typeName(part), typeName((*syntax.CmdSubst)(nil))))
					case '[':
						if lang == syntax.LangBash || lang == syntax.LangBats || lang == syntax.LangZsh {
							qt.Check(t, qt.Equals(typeName(part), typeName((*syntax.ArithmExp)(nil))))
						} else {
							qt.Check(t, qt.Equals(typeName(part), typeName((*syntax.Lit)(nil))))
						}
					default:
						qt.Check(t, qt.Equals(typeName(part), typeName((*syntax.ParamExp)(nil))))
					}
				}
			}
		})
	}
	const source = "f p/$" + continued + continued + "()/end\n"
	file := parseContinuation(t, syntax.LangZsh, source)
	decl := file.Stmts[0].Cmd.(*syntax.FuncDecl)
	qt.Assert(t, qt.HasLen(decl.Names, 2))
	qt.Check(t, qt.Equals(decl.Names[0].Value, "f"))
	qt.Check(t, qt.Equals(decl.Names[1].Value, "p/$"))
	qt.Check(t, qt.Equals(decl.Names[1].End().Offset(), uint(5)))
	qt.Check(t, qt.Equals(decl.Body.Cmd.(*syntax.CallExpr).Args[0].Lit(), "/end"))
	printed := formatContinuation(t, syntax.LangZsh, file)
	qt.Check(t, qt.Equals(printed, "f p/$ () /end\n"))
	reparsed := parseContinuation(t, syntax.LangZsh, printed)
	qt.Check(t, qt.Equals(formatContinuation(t, syntax.LangZsh, reparsed), printed))

	const grouped = "f $" + continued + continued
	for _, body := range []string{"((:; :))", "((: && :))", "((: </dev/null))", "(((2 > 1)))"} {
		_, err := syntax.NewParser(syntax.Variant(syntax.LangZsh)).Parse(strings.NewReader(grouped+body), "")
		qt.Check(t, qt.ErrorMatches(err, ".*terminates a Zsh parenthesized word"))
	}
	for _, body := range []string{"((printf x | cat))", "(printf '%s' \"$(printf x; :)\")"} {
		file := parseContinuation(t, syntax.LangZsh, grouped+body)
		printed := formatContinuation(t, syntax.LangZsh, file)
		qt.Check(t, qt.Equals(formatContinuation(t, syntax.LangZsh, parseContinuation(t, syntax.LangZsh, printed)), printed))
	}

	// Known divergence. In a Zsh parenthesized word, the closing parenthesis
	// can terminate the word even when it follows a command comment.
	_, err := syntax.NewParser(syntax.Variant(syntax.LangZsh)).Parse(strings.NewReader(grouped+"(printf ok # tail)"), "")
	qt.Check(t, qt.IsNotNil(err))
}

func TestZshKeywordFunctionDollarNames(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangZsh
	for _, tc := range []struct {
		name, source, want string
		names              []string
		parens             bool
		body               string
	}{
		{"single", "function p/$ { :; }\n", "function p/$ { :; }\n", []string{"p/$"}, false, "*syntax.Block"},
		{"standalone dollar", "function $ { :; }\n", "function $ { :; }\n", []string{"$"}, false, "*syntax.Block"},
		{"multiple", "function f p/$ { :; }\n", "function f p/$ { :; }\n", []string{"f", "p/$"}, false, "*syntax.Block"},
		{"name after dollar", "function p/$ f { :; }\n", "function p/$ f { :; }\n", []string{"p/$", "f"}, false, "*syntax.Block"},
		{"continued header", "function f " + continued + "p/$ () { :; }\n", "function f p/$ () { :; }\n", []string{"f", "p/$"}, true, "*syntax.Block"},
		{"split header", "function f  \np/$ () { :; }\n", "function f\np/$ () { :; }\n", []string{"f"}, false, "*syntax.FuncDecl"},
		{"split before a call", "function f\np/$ (:)\n", "function f\np/$ (:)\n", []string{"f"}, false, "*syntax.CallExpr"},
		{"continuation after dollar", "function f p/$" + continued + " () { :; }\n", "function f p/$ () { :; }\n", []string{"f", "p/$"}, true, "*syntax.Block"},
		{"two continuations after dollar", "function f p/$" + continued + continued + "() { :; }\n", "function f p/$ () { :; }\n", []string{"f", "p/$"}, true, "*syntax.Block"},
		{"newline after dollar", "function f p/$\n () { :; }\n", "function f p/$\n() { :; }\n", []string{"f", "p/$"}, false, "*syntax.FuncDecl"},
		{"short body", "function p/$ f\n : ok\n", "function p/$ f\n: ok\n", []string{"p/$", "f"}, false, "*syntax.CallExpr"},
		{"semicolon before brace", "function f p/$;{ :; }\n", "function f p/$ { :; }\n", []string{"f", "p/$"}, false, "*syntax.Block"},
		{"semicolon before call", "function f p/$; echo hi\n", "function f p/$\necho hi\n", []string{"f", "p/$"}, false, "*syntax.CallExpr"},
		{"semicolon before declaration", "function f p/$; g () { :; }\n", "function f p/$\ng() { :; }\n", []string{"f", "p/$"}, false, "*syntax.FuncDecl"},
		// Known divergence. Zsh expands these words as names. Preserve
		// the legacy call representation and the default formatter's output.
		{"another dollar word part", "function f p/$ $name\n", "function f p/$ $name\n", []string{"f"}, false, "*syntax.CallExpr"},
		{"parenthesized word", "function f p/$ (N)\n", "function f p/$ (N)\n", []string{"f"}, false, "*syntax.CallExpr"},
		{"continued header with literal dollar parts", "function f " + continued + "p/$ a$: () { :; }\n", "function f p/$ a$:() { :; }\n", []string{"f", "p/$", "a$:"}, true, "*syntax.Block"},
		{"literal part before raw dollar name", "function f " + continued + "a$: p/$ () { :; }\n", "function f a$: p/$ () { :; }\n", []string{"f", "a$:", "p/$"}, true, "*syntax.Block"},
		{"adjacent redirect", "function f p/$> /dev/null { :; }\n", "function f p/$ { :; } >/dev/null\n", []string{"f", "p/$"}, false, "*syntax.Block"},
		{"implicit empty body", "function p/$", "function p/$\n", []string{"p/$"}, false, "<nil>"},
		{"implicit empty body with parentheses", "function p/$ ()\n", "function p/$ ()\n", []string{"p/$"}, true, "<nil>"},
		{"implicit empty body with more names", "function f p/$ echo hi\n", "function f p/$ echo hi\n", []string{"f", "p/$", "echo", "hi"}, false, "<nil>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			file := parseContinuation(t, lang, tc.source)
			decl := file.Stmts[0].Cmd.(*syntax.FuncDecl)
			qt.Check(t, qt.IsTrue(decl.RsrvWord))
			qt.Check(t, qt.Equals(decl.Parens, tc.parens))
			qt.Check(t, qt.Equals(typeName(decl.Body.Cmd), tc.body))
			names := decl.Names
			if decl.Name != nil {
				qt.Check(t, qt.IsNil(names))
				names = []*syntax.Lit{decl.Name}
			}
			qt.Assert(t, qt.HasLen(names, len(tc.names)))
			offset := len("function ")
			for i, name := range names {
				want := tc.names[i]
				qt.Check(t, qt.Equals(name.Value, want))
				offset += strings.Index(tc.source[offset:], want)
				before := tc.source[:offset]
				line := uint(strings.Count(before, "\n") + 1)
				col := uint(offset - strings.LastIndexByte(before, '\n'))
				qt.Check(t, qt.Equals(name.Pos(), syntax.NewPos(uint(offset), line, col)))
				offset += len(want)
				qt.Check(t, qt.Equals(name.End(), syntax.NewPos(uint(offset), line, col+uint(len(want)))))
			}
			if tc.name == "split header" {
				body := decl.Body.Cmd.(*syntax.FuncDecl)
				qt.Assert(t, qt.IsNotNil(body.Name))
				qt.Check(t, qt.Equals(body.Name.Value, "p/$"))
				qt.Check(t, qt.IsTrue(body.Parens))
			}
			if decl.Body.Cmd == nil {
				qt.Check(t, qt.Equals(decl.Body.Pos().Offset(), uint(len(strings.TrimSuffix(tc.source, "\n")))))
				qt.Check(t, qt.Equals(decl.Body.Pos(), decl.End()))
			}
			printed := formatContinuation(t, lang, file)
			qt.Check(t, qt.Equals(printed, tc.want))
			reparsed := parseContinuation(t, lang, printed)
			qt.Check(t, qt.Equals(formatContinuation(t, lang, reparsed), printed))
		})
	}
}

func TestZshKeywordFunctionEmptyBeforeOperator(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangZsh
	const source = "function f p/$&& true\n"
	file := parseContinuation(t, lang, source)
	operator := file.Stmts[0].Cmd.(*syntax.BinaryCmd)
	qt.Check(t, qt.Equals(operator.Op, syntax.AndStmt))
	decl := operator.X.Cmd.(*syntax.FuncDecl)
	qt.Check(t, qt.IsNil(decl.Body.Cmd))
	qt.Check(t, qt.Equals(decl.End(), operator.OpPos))
	printed := formatContinuation(t, lang, file)
	qt.Check(t, qt.Equals(printed, "function f p/$ && true\n"))
	qt.Check(t, qt.Equals(formatContinuation(t, lang, parseContinuation(t, lang, printed)), printed))
}

func TestZshKeywordFunctionEmptyBeforeCloser(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangZsh
	for _, source := range []string{
		"{ function f p/$ }\n",
		"{ function f p/$}\n",
		"{ function f p/$\n}\n",
		"case x in x) function p/$;; esac\n",
		"x=\"$(function p/$)\"\n",
	} {
		file := parseContinuation(t, lang, source)
		var decl *syntax.FuncDecl
		syntax.Walk(file, func(node syntax.Node) bool {
			if function, ok := node.(*syntax.FuncDecl); ok {
				decl = function
			}
			return true
		})
		qt.Assert(t, qt.IsNotNil(decl), qt.Commentf("source %q", source))
		qt.Check(t, qt.IsNil(decl.Body.Cmd))
		qt.Check(t, qt.Equals(decl.End().Offset(), uint(strings.LastIndexByte(source, '$')+1)))
		printed := formatContinuation(t, lang, file)
		qt.Check(t, qt.Equals(formatContinuation(t, lang, parseContinuation(t, lang, printed)), printed))
	}
}

func TestDollarContinuationPositionsAndFormatting(t *testing.T) {
	t.Parallel()
	for _, lang := range continuationVariants {
		t.Run(lang.String(), func(t *testing.T) {
			const hdoc = "cat <<\"$" + continued + "[x]\"\nbody\n$[x]\n"
			file := parseContinuation(t, lang, hdoc)
			quoted := file.Stmts[0].Redirs[0].Word.Parts[0].(*syntax.DblQuoted)
			dollar := quoted.Parts[0].(*syntax.Lit)
			qt.Check(t, qt.Equals(dollar.Value, "$"))
			qt.Check(t, qt.Equals(dollar.End(), syntax.NewPos(8, 1, 9)))
			qt.Check(t, qt.Equals(formatContinuation(t, lang, file), hdoc))

			const comment = "echo A # x\\\r \necho B\n"
			file = parseContinuation(t, lang, comment)
			qt.Check(t, qt.HasLen(file.Stmts, 2))
			printed := formatContinuation(t, lang, file)
			qt.Check(t, qt.IsTrue(strings.HasSuffix(printed, "# x\\\r \necho B\n")))
			reparsed := parseContinuation(t, lang, printed)
			qt.Check(t, qt.HasLen(reparsed.Stmts, 2))
			qt.Check(t, qt.Equals(formatContinuation(t, lang, reparsed), printed))
		})
	}
}

func TestContinuedNotEqual(t *testing.T) {
	t.Parallel()
	for _, lang := range continuationVariants {
		t.Run(lang.String(), func(t *testing.T) {
			const source = "echo $((1 !" + continued + "= 2))\n"
			file := parseContinuation(t, lang, source)
			part := file.Stmts[0].Cmd.(*syntax.CallExpr).Args[1].Parts[0].(*syntax.ArithmExp)
			expr := part.X.(*syntax.BinaryArithm)
			qt.Check(t, qt.Equals(expr.Op, syntax.Neq))
			qt.Check(t, qt.Equals(expr.OpPos.Offset(), uint(strings.IndexByte(source, '!'))))
			qt.Check(t, qt.Equals(part.End().Offset(), uint(len(source)-1)))
			printed := formatContinuation(t, lang, file)
			qt.Check(t, qt.Equals(formatContinuation(t, lang, parseContinuation(t, lang, printed)), printed))
		})
	}
}

func TestZshDollarHashDisambiguation(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangZsh
	parser := syntax.NewParser(syntax.Variant(lang))
	for _, prefix := range []string{"", continued, continued + continued} {
		for _, form := range []string{"^^#-A", "^" + continued + "^#-A", "#?failed"} {
			_, err := parser.Parse(strings.NewReader("echo \"${"+prefix+form+"}\"\n"), "")
			qt.Check(t, qt.IsNotNil(err))
		}
		for _, form := range []string{"##", "##X", "###X", "#*+A", "#$((1+1))", "#$[1,2]", "#x", "(u)#x", "%2", "^^x"} {
			src := "echo \"${" + prefix + form + "}\"\n"
			file := parseContinuation(t, lang, src)
			quoted := file.Stmts[0].Cmd.(*syntax.CallExpr).Args[1].Parts[0].(*syntax.DblQuoted)
			param := quoted.Parts[0].(*syntax.ParamExp)
			switch form {
			case "##":
				qt.Check(t, qt.IsTrue(param.Length))
				qt.Check(t, qt.Equals(param.Param.Value, "#"))
			case "##X", "###X":
				qt.Check(t, qt.IsFalse(param.Length))
				qt.Check(t, qt.Equals(param.Param.Value, "#"))
				qt.Check(t, qt.Equals(param.Exp.Op.String(), form[1:len(form)-1]))
				qt.Check(t, qt.Equals(param.Exp.Word.Lit(), "X"))
			case "#*+A":
				qt.Check(t, qt.IsTrue(param.Length))
				qt.Check(t, qt.Equals(param.Param.Value, "*"))
				qt.Check(t, qt.Equals(param.Exp.Word.Lit(), "A"))
			case "#$((1+1))", "#$[1,2]":
				qt.Check(t, qt.IsTrue(param.Length))
				qt.Check(t, qt.Equals(typeName(param.NestedParam), typeName((*syntax.ArithmExp)(nil))))
			}
			printed := formatContinuation(t, lang, file)
			qt.Check(t, qt.Equals(formatContinuation(t, lang, parseContinuation(t, lang, printed)), printed))
		}
	}
}

func TestZshContinuationInNestedParameter(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangZsh
	for _, nested := range []string{"$(printf ok)", "$((1+1))"} {
		src := "printf '<%s>\\n' \"${" + continued + "\"" + nested + "\"}\"\n"
		printed := formatContinuation(t, lang, parseContinuation(t, lang, src))
		qt.Check(t, qt.Equals(formatContinuation(t, lang, parseContinuation(t, lang, printed)), printed))
	}
}

func TestZshContinuationInSubscriptAndOperand(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangZsh
	const grouped = "a=(one two); printf '<%s>\\n' $" + continued + continued
	for _, op := range []string{">", "&&"} {
		src := grouped + "(printf %s ${a[2" + op + "1]})\n"
		printed := formatContinuation(t, lang, parseContinuation(t, lang, src))
		qt.Check(t, qt.Equals(formatContinuation(t, lang, parseContinuation(t, lang, printed)), printed))
	}
	const indented = "set -- 1 2\nif :; then\n\tprintf '<%s>\\n' \"${" + continued + "#*+A}\"\nfi\n"
	printed := formatContinuation(t, lang, parseContinuation(t, lang, indented))
	qt.Check(t, qt.IsTrue(strings.Contains(printed, "#*+"+continued+"A")))
	qt.Check(t, qt.Equals(formatContinuation(t, lang, parseContinuation(t, lang, printed)), printed))

	const special = "echo \"${#?" + continued + "}\"\n"
	file := parseContinuation(t, lang, special)
	arg := file.Stmts[0].Cmd.(*syntax.CallExpr).Args[1].Parts[0].(*syntax.DblQuoted)
	param := arg.Parts[0].(*syntax.ParamExp).Param
	qt.Check(t, qt.Equals(param.End().Offset(), uint(strings.IndexByte(special, '?')+1)))
}

func TestZshContinuationInColonOperator(t *testing.T) {
	t.Parallel()
	const lang = syntax.LangZsh
	for _, prefix := range []string{"+", "#"} {
		src := "x=abcabc; printf '<%s>\\n' \"${" + continued + prefix + "x:" + continued + "-1}\"\n"
		file := parseContinuation(t, lang, src)
		arg := file.Stmts[1].Cmd.(*syntax.CallExpr).Args[2].Parts[0].(*syntax.DblQuoted)
		param := arg.Parts[0].(*syntax.ParamExp)
		qt.Assert(t, qt.IsNotNil(param.Exp))
		qt.Check(t, qt.Equals(param.Exp.Op, syntax.DefaultUnsetOrNull))
		printed := formatContinuation(t, lang, file)
		qt.Check(t, qt.Equals(formatContinuation(t, lang, parseContinuation(t, lang, printed)), printed))
	}
}
