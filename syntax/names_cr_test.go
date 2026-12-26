package syntax

import (
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/go-quicktest/qt"
)

// The expected words are the arguments printed by Bash, dash, mksh, and Zsh;
// see the "bare CR" cases in [TestEscapeEdgeRoundTrip].
func TestBareCarriageReturns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		src  string
		want []string
	}{
		{"p/a\r/q", []string{"p/a\r/q"}},
		{"foo\r", []string{"foo\r"}},
		{"\rfoo \r", []string{"\rfoo", "\r"}},
		{"foo a\rb\t\r#c", []string{"foo", "a\rb", "\r#c"}},
		{"foo\r\r\nbar", []string{"foo\r", "bar"}},
		// The CR of a CRLF line ending is not part of the last word. The shells
		// do keep it, but the tree has always accepted CRLF files.
		{"foo\r\nbar \r\n", []string{"foo", "bar"}},
	} {
		for lang := range langResolvedVariants.bits() {
			f, err := NewParser(Variant(lang)).Parse(newStrictReader(tc.src), "")
			qt.Assert(t, qt.IsNil(err))
			var got []string
			Walk(f, func(node Node) bool {
				if w, ok := node.(*Word); ok {
					got = append(got, w.Lit())
					if !strings.Contains(tc.src, "\r\n") {
						start, end := w.Pos().Offset(), w.End().Offset()
						qt.Check(t, qt.Equals(tc.src[start:end], w.Lit()))
					}
				}
				return true
			})
			qt.Check(t, qt.DeepEquals(got, tc.want), qt.Commentf("%s: %q", lang, tc.src))
		}
	}
}

func TestZshUnicodeNamePositions(t *testing.T) {
	t.Parallel()
	const src = "α=(a b c); print -l $α"
	f, err := NewParser(Variant(LangZsh)).Parse(newStrictReader(src), "")
	qt.Assert(t, qt.IsNil(err))
	name := f.Stmts[0].Cmd.(*CallExpr).Assigns[0].Name
	qt.Check(t, qt.Equals(name.Value, "α"))
	qt.Check(t, qt.Equals(src[name.Pos().Offset():name.End().Offset()], "α"))

	args := f.Stmts[1].Cmd.(*CallExpr).Args
	qt.Assert(t, qt.HasLen(args[2].Parts, 1))
	pe := args[2].Parts[0].(*ParamExp)
	qt.Check(t, qt.IsTrue(pe.Short))
	qt.Check(t, qt.Equals(pe.Param.Value, "α"))
	qt.Check(t, qt.Equals(src[pe.Pos().Offset():pe.End().Offset()], "$α"))
}

func TestBareCarriageReturnEndAtEOF(t *testing.T) {
	t.Parallel()
	for _, src := range []string{"echo a\r", "echo $x\r", "echo $((1 + 2))\r", "echo 'a'\r", "echo \r", "'\r'"} {
		for name, reader := range map[string]func(io.Reader) io.Reader{
			"whole":        func(r io.Reader) io.Reader { return r },
			"one byte":     iotest.OneByteReader,
			"data and EOF": iotest.DataErrReader,
		} {
			f, err := NewParser().Parse(reader(strings.NewReader(src)), "")
			qt.Assert(t, qt.IsNil(err))
			qt.Check(t, qt.Equals(f.End().Offset(), uint(len(src))), qt.Commentf("%s: %q", name, src))
		}
	}
}

// Zsh reads $varé as the parameter varé, so the braces must stay even when
// the printer does not know the dialect.
func TestMinifyKeepsBracesBeforeUnicodeName(t *testing.T) {
	t.Parallel()
	for lang := range langResolvedVariants.bits() {
		const src = "echo ${var}é \"${var}é\" ${var}€\n"
		f, err := NewParser(Variant(lang)).Parse(strings.NewReader(src), "")
		qt.Assert(t, qt.IsNil(err))
		var out strings.Builder
		qt.Assert(t, qt.IsNil(NewPrinter(Minify(true)).Print(&out, f)))
		qt.Check(t, qt.Equals(out.String(), "echo ${var}é \"${var}é\" $var€\n"))
	}
}
