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
				_, arithmetic := f.Stmts[0].Cmd.(*CallExpr).Args[1].Parts[0].(*ArithmExp)
				qt.Check(t, qt.IsTrue(arithmetic))
			}

			const continuedCloser = "echo $((1)\\\n\\\n)tail"
			f, err := p.Parse(iotest.OneByteReader(strings.NewReader(continuedCloser)), "")
			qt.Assert(t, qt.IsNil(err))
			parts := f.Stmts[0].Cmd.(*CallExpr).Args[1].Parts
			if lang == LangZsh {
				cmd := parts[0].(*CmdSubst)
				qt.Check(t, qt.Equals(cmd.Right, NewPos(14, 3, 1)))
				qt.Check(t, qt.Equals(cmd.End(), parts[1].Pos()))
				return
			}
			ar := parts[0].(*ArithmExp)
			qt.Check(t, qt.Equals(ar.Left, NewPos(5, 1, 6)))
			qt.Check(t, qt.Equals(ar.Right, NewPos(9, 1, 10)))
			qt.Check(t, qt.Equals(ar.RightEnd, NewPos(15, 3, 2)))
			qt.Check(t, qt.Equals(ar.End(), parts[1].Pos()))
			qt.Check(t, qt.Equals(parts[1].(*Lit).Value, "tail"))
		})
	}
}

func TestAmbiguousArithmeticRejections(t *testing.T) {
	t.Parallel()
	for lang := range langResolvedVariants.bits() {
		t.Run(lang.String(), func(t *testing.T) {
			t.Parallel()
			p := NewParser(Variant(lang), KeepComments(true))
			for _, opener := range []string{"$((", "$(\\\n("} {
				for _, body := range []string{
					"printf first))", "printf one # ' ))\n); printf two)",
					"cat <<'EOF'\n))\nEOF\n); printf second)",
				} {
					for _, quote := range []string{"", "\""} {
						src := "echo " + quote + opener + body + quote + "\n"
						_, err := p.Parse(iotest.OneByteReader(newStrictReader(src)), "")
						qt.Check(t, qt.IsNotNil(err), qt.Commentf("%q", src))
					}
				}
			}
		})
	}
}

func TestNestedFallbackKeepsComments(t *testing.T) {
	t.Parallel()
	const src = "echo $(( $((printf 1); printf 2 # kept\n) + 0 ))"
	for lang := range (langBashLike | LangZsh).bits() {
		t.Run(lang.String(), func(t *testing.T) {
			p := NewParser(Variant(lang), KeepComments(true))
			f, err := p.Parse(iotest.OneByteReader(newStrictReader(src)), "")
			qt.Assert(t, qt.IsNil(err))
			printed, err := strPrint(NewPrinter(printerVariant(lang)), f)
			qt.Assert(t, qt.IsNil(err))
			qt.Check(t, qt.IsTrue(strings.Contains(printed, "# kept")))
		})
	}
}

func TestMkshArithmeticFallbackContext(t *testing.T) {
	t.Parallel()
	const cmd = `"$((printf 1); printf 2)"`
	p := NewParser(Variant(LangMirBSDKorn))
	for _, src := range []string{
		"echo $(( $((printf 1); printf 2) + 0 ))",
		"echo $(( $(echo " + cmd + ") + 0 ))",
	} {
		_, err := p.Parse(newStrictReader(src), "")
		qt.Check(t, qt.IsNotNil(err))
	}
	for _, src := range []string{
		"echo " + cmd,
		"echo $(( `echo " + cmd + "` + 0 ))",
	} {
		_, err := p.Parse(newStrictReader(src), "")
		qt.Check(t, qt.IsNil(err))
	}
}

func TestPOSIXArithmeticDoesNotFallBack(t *testing.T) {
	t.Parallel()
	p := NewParser(Variant(LangPOSIX))
	for _, opener := range []string{"$((", "$(\\\n(", "$\\\n(\\\n("} {
		for _, rest := range []string{
			"printf first))", "printf first); printf second)", "printf first) )",
			"foo) )", "echo a); (echo b))",
		} {
			src := "echo " + opener + rest
			_, err := p.Parse(iotest.OneByteReader(strings.NewReader(src)), "")
			qt.Check(t, qt.IsNotNil(err), qt.Commentf("%q", src))
		}
	}
	f, err := p.Parse(strings.NewReader("echo $(\\\n (printf first); printf second)"), "")
	qt.Assert(t, qt.IsNil(err))
	_, command := f.Stmts[0].Cmd.(*CallExpr).Args[1].Parts[0].(*CmdSubst)
	qt.Check(t, qt.IsTrue(command))
}

func BenchmarkNestedArithmeticDisambiguation(b *testing.B) {
	const depth = 256
	for _, tc := range []struct {
		name, opener, inner, closer string
		lang                        LangVariant
	}{
		{"compact", "$((", "1", "))", LangBash},
		{"split-opener-bash", "$(\\\n(", "1", "))", LangBash},
		{"split-opener-posix", "$(\\\n(", "1", "))", LangPOSIX},
		{"split-closer", "$((", "1", ")\\\n)", LangBash},
		{"compact-command", "$((a=", "1", "); printf 1)", LangBash},
		{"split-command", "$(\\\n(a=", "1", "); printf 1)", LangBash},
		{"mixed-command", "$(( $(printf %s ", "1", ") + 0))", LangBash},
	} {
		src := "echo " + strings.Repeat(tc.opener, depth) + tc.inner + strings.Repeat(tc.closer, depth)
		b.Run(tc.name, func(b *testing.B) {
			p := NewParser(Variant(tc.lang))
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
