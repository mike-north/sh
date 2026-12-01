package syntax_test

import (
	"bytes"
	"fmt"
	"io"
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
					qt.Check(t, qt.IsTrue(arithmetic))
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
	arg := file.Stmts[0].Cmd.(*syntax.CallExpr).Args[1]
	qt.Check(t, qt.Equals(typeName(arg.Parts[1]), typeName((*syntax.CmdSubst)(nil))))
	formatContinuation(t, syntax.LangZsh, file)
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
			qt.Check(t, qt.Equals(dollar.End(), syntax.NewPos(9, 1, 9)))
			qt.Check(t, qt.Equals(formatContinuation(t, lang, file), hdoc))

			const comment = "echo A # x\\\r \necho B\n"
			file = parseContinuation(t, lang, comment)
			qt.Check(t, qt.HasLen(file.Stmts, 2))
			printed := formatContinuation(t, lang, file)
			qt.Check(t, qt.IsTrue(strings.HasSuffix(printed, "# x\\\necho B\n")))
			qt.Check(t, qt.HasLen(parseContinuation(t, lang, printed).Stmts, 1))
		})
	}
}

func TestContinuedNotEqual(t *testing.T) {
	t.Parallel()
	for _, lang := range continuationVariants {
		t.Run(lang.String(), func(t *testing.T) {
			const source = "echo $((1 !" + continued + "= 2))\n"
			_, err := syntax.NewParser(syntax.Variant(lang)).Parse(strings.NewReader(source), "")
			qt.Check(t, qt.ErrorMatches(err, ".*not a valid arithmetic operator:.*"))
		})
	}
}

func TestZshDollarHashDisambiguation(t *testing.T) {
	t.Parallel()
	parser := syntax.NewParser(syntax.Variant(syntax.LangZsh))
	for _, form := range []string{"##X", "###X", "^^#-A", "^" + continued + "^#-A"} {
		file, err := parser.Parse(strings.NewReader("echo \"${"+form+"}\"\n"), "")
		if form == "^^#-A" {
			qt.Assert(t, qt.IsNil(err))
			qt.Check(t, qt.IsNil(syntax.NewPrinter().Print(io.Discard, file)))
		} else {
			qt.Check(t, qt.IsNotNil(err))
		}
	}
}
