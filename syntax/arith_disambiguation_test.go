package syntax

import (
	"strings"
	"testing"
	"testing/iotest"

	"github.com/go-quicktest/qt"
)

func TestArithmeticDisambiguation(t *testing.T) {
	t.Parallel()
	for lang := range langResolvedVariants.bits() {
		t.Run(lang.String(), func(t *testing.T) {
			t.Parallel()
			p := NewParser(Variant(lang))
			for _, src := range []string{"echo $(\\\n(1 !\\\n= 2))", "echo $(\\\n(1+2))"} {
				f, err := p.Parse(iotest.OneByteReader(strings.NewReader(src)), "")
				qt.Assert(t, qt.IsNil(err))
				_, command := f.Stmts[0].Cmd.(*CallExpr).Args[1].Parts[0].(*CmdSubst)
				qt.Check(t, qt.IsTrue(command))
			}

			const continuedCloser = "echo $((1)\\\n\\\n)tail"
			_, err := p.Parse(iotest.OneByteReader(strings.NewReader(continuedCloser)), "")
			qt.Check(t, qt.IsNotNil(err))
		})
	}
}

func BenchmarkNestedArithmeticDisambiguation(b *testing.B) {
	const depth = 256
	for _, tc := range []struct {
		name, opener, inner, closer string
	}{
		{"compact", "$((", "1", "))"},
		{"split", "$(\\\n(", "1", "))"},
		{"split-closer", "$((", "1", ")\\\n)"},
		{"split-command", "$(\\\n(a=", "1", "); printf 1)"},
	} {
		src := "echo " + strings.Repeat(tc.opener, depth) + tc.inner + strings.Repeat(tc.closer, depth)
		b.Run(tc.name, func(b *testing.B) {
			p := NewParser()
			b.ReportAllocs()
			b.SetBytes(int64(len(src)))
			for b.Loop() {
				// Some spellings are rejected at the base ref. Measure both
				// here so the same benchmark can run against either revision.
				p.Parse(strings.NewReader(src), "")
			}
		})
	}
}
