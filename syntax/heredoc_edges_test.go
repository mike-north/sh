// Copyright (c) 2026, Daniel Martí <mvdan@mvdan.cc>
// See LICENSE for licensing information

package syntax

import (
	"strings"
	"testing"
	"testing/iotest"

	"github.com/go-quicktest/qt"
)

func TestHeredocPhysicalCloser(t *testing.T) {
	t.Parallel()
	const shellVariants = LangBash | LangBats | LangPOSIX | LangMirBSDKorn | LangZsh
	for _, tc := range []struct {
		name, opener, body, physical string
		lang                         LangVariant
		startCol, endCol             uint
	}{
		{"plain", "<<EOF\n", "", "EOF", shellVariants, 1, 4},
		{"tab stripping", "<<-'é'\n", "", "\t\té", shellVariants, 3, 5},
		{"empty at EOF", "<<-''\n", "", "\t", shellVariants, 2, 2},
		{"CRLF", "<<'EOF'\r\n", "EOF\n", "EOF\r", shellVariants, 1, 5},
		{"bare CR before comment", "<<EOF\r # comment\n", "EOF\n", "EOF\r", shellVariants, 1, 5},
		{"CR in quoted word", "<<-'EOF\r'\n", "\tEOF\n", "\tEOF\r", shellVariants, 2, 6},
		{"CR in unquoted word", "<<-EOF\r\n", "\tEOF\n", "\tEOF\r", shellVariants, 2, 6},
		// Adding len("EOF") to ClosePos falls short, and there is no Hdoc.
		{"ignored NUL in closer", "<<'EOF'\n", "", "E\x00OF", shellVariants &^ LangZsh, 1, 5},
		{"Zsh NUL as closer", "<<$'\\0'\n", "", "\x00", LangZsh, 1, 2},
		{"Zsh control escape", "<<$'\\C-A'\n", "C-A\n", "\x01", LangZsh, 1, 2},
		{"Zsh Unicode after control", "<<$'\\C-\\u0041'\n", "\x01\n", "A", LangZsh, 1, 2},
		{"Zsh control after Unicode", "<<$'\\C-\\u0041b'\n", "\x01b\nA\n", "A\x02", LangZsh, 1, 3},
		{"Zsh digitless hexadecimal escape", "<<$'\\C-\\x'\n", "", "\x00", LangZsh, 1, 2},
	} {
		for lang := range tc.lang.bits() {
			t.Run(tc.name+"/"+lang.String(), func(t *testing.T) {
				t.Parallel()
				prefix := "cat " + tc.opener + tc.body
				src := prefix + tc.physical
				if tc.name != "empty at EOF" {
					src += "\n"
				}
				f, err := NewParser(Variant(lang)).Parse(iotest.OneByteReader(strings.NewReader(src)), "")
				qt.Assert(t, qt.IsNil(err))
				r := f.Stmts[0].Redirs[0]
				if tc.body == "" && !strings.HasPrefix(tc.physical, "\t") {
					qt.Check(t, qt.IsNil(r.Hdoc))
				}
				line := uint(1 + strings.Count(prefix, "\n"))
				qt.Check(t, qt.Equals(r.ClosePos, NewPos(uint(len(prefix))+tc.startCol-1, line, tc.startCol)))
				qt.Check(t, qt.Equals(r.CloseEnd, NewPos(uint(len(prefix+tc.physical)), line, tc.endCol)))
			})
		}
	}
}

func TestHeredocEdgeFormatting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		lang      LangVariant
		src, want string
	}{
		{
			name: "bash warning", lang: LangBash,
			src: "cat <<'EOF'\nEOF\r\nlast",
		},
		{
			name: "partial backquote", lang: LangBash | LangPOSIX | LangZsh,
			src: "printf '<%s>\\n' \"`wc -c <<-'EOF'\nEOF\r\nlast`\"\n",
		},
		{
			name: "partial backquote with a continuation", lang: LangBash | LangPOSIX | LangZsh,
			src:  "printf '<%s>\\n' \"`wc -c <<-'EOF'\nEOF\r\n\\\n\t`\"\n",
			want: "printf '<%s>\\n' \"`wc -c <<-'EOF'\nEOF\r\n\t`\"\n",
		},
		{
			name: "plain continuation", lang: LangAuto,
			src:  "cat <<EOF\n\\\nEOF\nprintf 'after\\n'\n",
			want: "cat <<EOF\nEOF\n\nprintf 'after\\n'\n",
		},
		{
			name: "plain continuation before an EOF closer", lang: LangAuto,
			src:  "<<EOF\n\\\nEOF",
			want: "<<EOF\nEOF\n",
		},
		{
			name: "continued closing word", lang: LangBash | LangMirBSDKorn | LangZsh,
			src:  "cat <<EOF\nE\\\nO\\\nF\nprintf 'after\\n'\n",
			want: "cat <<EOF\nEOF\n\nprintf 'after\\n'\n",
		},
		{
			name: "plain continuation followed by a body tab", lang: LangAuto,
			src: "cat <<EOF\n\\\n\tEOF\nprintf 'data\\n'\nEOF\n",
		},
		{
			name: "partial tab line after a NUL", lang: LangBash,
			src:  "wc -c <<-'EOF'\nEOF\r\n\x00\t",
			want: "wc -c <<-'EOF'\nEOF\r\n\t",
		},
		{
			name: "continued inner opener", lang: LangAuto,
			src:  "cat <<-OUT\n$(cat <<\"E\\\nOF\"\nbody\nEOF\n)\nOUT\n",
			want: "cat <<-OUT\n\t$(\n\t\tcat <<\"EOF\"\nbody\nEOF\n\t)\nOUT\n",
		},
		{
			name: "nested zsh continuation", lang: LangZsh,
			src:  "cat <<-A\n$(cat <<-:\n\\\n\t:\n:\n)\nA\n",
			want: "cat <<-A\n\t$(\n\t\tcat <<-:\n\\\n\t:\n\t\t:\n\t)\nA\n",
		},
		{
			name: "unclosed quoted dollar", lang: LangBash | LangPOSIX | LangZsh,
			src: "cat <<\"\\$\"\nbody\n\\$\n",
		},
		{
			name: "unclosed ANSI NUL", lang: LangBash | LangMirBSDKorn | LangZsh,
			src: "cat <<$'\\0'\nbody\n\\0\n",
		},
		{
			name: "closed Zsh ANSI NUL", lang: LangZsh,
			src: "cat <<$'\\0'\nbody\n\x00\nprintf 'after\\n'\n",
		},
	} {
		langs := tc.lang
		if langs == LangAuto {
			langs = LangBash | LangPOSIX | LangMirBSDKorn | LangZsh
		}
		for lang := range langs.bits() {
			t.Run(tc.name+"/"+lang.String(), func(t *testing.T) {
				t.Parallel()
				parser := NewParser(Variant(lang), KeepComments(true))
				printer := NewPrinter(printerVariant(lang))
				format := func(src string) string {
					f, err := parser.Parse(strings.NewReader(src), "")
					qt.Assert(t, qt.IsNil(err))
					var out strings.Builder
					qt.Assert(t, qt.IsNil(printer.Print(&out, f)))
					return out.String()
				}
				want := tc.want
				if want == "" {
					want = tc.src
				}
				got := format(tc.src)
				qt.Check(t, qt.Equals(got, want))
				qt.Check(t, qt.Equals(format(got), got))
			})
		}
	}
}

func TestPartialBackquoteHeredocLayouts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, source, want string
	}{
		{"CR after the opener", "printf '<%s>\\n' \"`cat <<''\r\nbody\n\n`\"\n", ""},
		{"inline comment", "printf '<%s>\\n' \"`cat <<'EOF' # note\r\nEOF\r\nlastEOF\n`\"\n",
			"printf '<%s>\\n' \"`cat <<'EOF' # note\nEOF\r\nlastEOF\n`\"\n"},
	} {
		for lang := range (LangBash | LangPOSIX | LangZsh).bits() {
			t.Run(tc.name+"/"+lang.String(), func(t *testing.T) {
				t.Parallel()
				parser := NewParser(Variant(lang), KeepComments(true))
				want := tc.want
				if want == "" {
					want = tc.source
				}
				source := tc.source
				for range 2 {
					f, err := parser.Parse(strings.NewReader(source), "")
					qt.Assert(t, qt.IsNil(err))
					var out strings.Builder
					qt.Assert(t, qt.IsNil(NewPrinter().Print(&out, f)))
					qt.Check(t, qt.Equals(out.String(), want))
					source = out.String()
				}
			})
		}
	}
}

func TestZshLiteralNULHeredocDelimiter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		word, closer string
	}{
		{"'A\x00B'", "A\x00B"},
		{"'\x00B'", "\x00B"},
		{"\"A\x00B\"", "A\x00B"},
		{"A\x00B", "A\x00B"},
		{"\x00B", "\x00B"},
		{"-\x00B", "\x00B"},
		{" '\x00B'", "\x00B"},
	} {
		t.Run(tc.word, func(t *testing.T) {
			t.Parallel()
			prefix := "cat <<" + tc.word + "\nbody\n"
			source := prefix + tc.closer + "\nprintf 'after\\n'\n"
			parser := NewParser(Variant(LangZsh))
			want := source
			if strings.HasPrefix(tc.word, " ") {
				want = strings.Replace(source, "<< ", "<<", 1)
			}
			if strings.HasPrefix(tc.word, "-") {
				want = strings.Replace(want, "\nbody\n", "\n\tbody\n", 1)
			}
			for range 2 {
				f, err := parser.Parse(iotest.OneByteReader(strings.NewReader(source)), "")
				qt.Assert(t, qt.IsNil(err))
				redir := f.Stmts[0].Redirs[0]
				qt.Check(t, qt.Equals(redir.CloseEnd.Offset()-redir.ClosePos.Offset(), uint(len(tc.closer))))
				for _, mode := range []LangVariant{LangAuto, LangZsh} {
					var out strings.Builder
					qt.Assert(t, qt.IsNil(NewPrinter(printerVariant(mode)).Print(&out, f)))
					qt.Check(t, qt.Equals(out.String(), want))
					source = out.String()
				}
			}
		})
	}
}

func TestNestedPartialBackquoteHeredoc(t *testing.T) {
	t.Parallel()
	for _, op := range []string{"<<", "<<-"} {
		for lang := range (LangBash | LangPOSIX | LangZsh).bits() {
			t.Run(op+"/"+lang.String(), func(t *testing.T) {
				t.Parallel()
				source := "cat <<-OUT\n`wc -c " + op + "'EOF'\nEOF\r\nlast`\nOUT\n"
				want := "cat <<-OUT\n\t`wc -c " + op + "'EOF'\nEOF\r\nlast`\nOUT\n"
				parser := NewParser(Variant(lang))
				printer := NewPrinter(printerVariant(lang))
				for range 2 {
					f, err := parser.Parse(strings.NewReader(source), "")
					qt.Assert(t, qt.IsNil(err))
					var out strings.Builder
					qt.Assert(t, qt.IsNil(printer.Print(&out, f)))
					qt.Check(t, qt.Equals(out.String(), want))
					source = out.String()
				}
			})
		}
	}
}

func TestNestedPartialBackquoteOnItsOwnLine(t *testing.T) {
	t.Parallel()
	const source = "cat <<-OUT\n`cat <<'EOF'\nEOF\r\nlastEOF\n`\nOUT\n"
	const want = "cat <<-OUT\n\t`cat <<'EOF'\nEOF\r\nlastEOF\n`\nOUT\n"
	for lang := range (LangBash | LangPOSIX | LangZsh).bits() {
		t.Run(lang.String(), func(t *testing.T) {
			t.Parallel()
			parser := NewParser(Variant(lang))
			printer := NewPrinter(printerVariant(lang))
			input := source
			for range 2 {
				f, err := parser.Parse(strings.NewReader(input), "")
				qt.Assert(t, qt.IsNil(err))
				var out strings.Builder
				qt.Assert(t, qt.IsNil(printer.Print(&out, f)))
				qt.Check(t, qt.Equals(out.String(), want))
				input = out.String()
			}
		})
	}
}

func TestZshControlQuoteHeredoc(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, source string
		closed       bool
	}{
		{"unclosed", "cat <<$'\\c@'\nbody\n\x00\nprintf AFTER\n", false},
		{"closed", "cat <<$'\\c@'\nbody\nc@\nprintf AFTER\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			parser := NewParser(Variant(LangZsh))
			input := tc.source
			for range 2 {
				f, err := parser.Parse(strings.NewReader(input), "")
				qt.Assert(t, qt.IsNil(err))
				redir := f.Stmts[0].Redirs[0]
				qt.Check(t, qt.Equals(redir.ClosePos.IsValid(), tc.closed))
				qt.Check(t, qt.Equals(redir.CloseEnd.IsValid(), tc.closed))
				if !tc.closed {
					qt.Check(t, qt.Equals(len(f.Stmts), 1))
					qt.Check(t, qt.Equals(redir.Hdoc.Lit(), "body\n\x00\nprintf AFTER\n"))
				}
				for _, mode := range []LangVariant{LangAuto, LangZsh} {
					var out strings.Builder
					qt.Assert(t, qt.IsNil(NewPrinter(printerVariant(mode)).Print(&out, f)))
					qt.Check(t, qt.Equals(out.String(), tc.source))
					input = out.String()
				}
			}
		})
	}
}

func TestDebugPrintHeredocRedirect(t *testing.T) {
	t.Parallel()
	f, err := NewParser().Parse(strings.NewReader("cat <<EOF\nbody\nEOF\n"), "")
	qt.Assert(t, qt.IsNil(err))
	var out strings.Builder
	qt.Assert(t, qt.IsNil(DebugPrint(&out, f)))
	qt.Check(t, qt.IsTrue(strings.Contains(out.String(), "CloseEnd: 3:4")))
}
