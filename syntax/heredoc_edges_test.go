// Copyright (c) 2026, Daniel Martí <mvdan@mvdan.cc>
// See LICENSE for licensing information

package syntax

import (
	"strings"
	"testing"

	"github.com/go-quicktest/qt"
)

func TestHeredocPhysicalCloser(t *testing.T) {
	t.Parallel()

	// Bash ignores a NUL while matching the closing word. It still occupies
	// a byte of the source, so adding len("EOF") to ClosePos falls short.
	const src = "cat <<'EOF'\nE\x00OF\n"
	f, err := NewParser().Parse(strings.NewReader(src), "")
	qt.Assert(t, qt.IsNil(err))
	r := f.Stmts[0].Redirs[0]
	qt.Check(t, qt.IsNil(r.Hdoc))
	qt.Check(t, qt.Equals(r.ClosePos, NewPos(12, 2, 1)))
	qt.Check(t, qt.Equals(posAddCol(r.ClosePos, len("EOF")), NewPos(15, 2, 4)))
}

func TestHeredocEdgeFormatting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		lang      LangVariant
		src, want string
		parseErr  string
		printErr  string
		second    string
	}{
		{
			name: "bash warning", lang: LangBash,
			src:  "cat <<'EOF'\nEOF\r\nlast",
			want: "cat <<'EOF'\nEOF\r\nlast\nEOF\n",
		},
		{
			name: "partial backquote", lang: LangPOSIX,
			src:  "printf '<%s>\\n' \"`wc -c <<-'EOF'\nEOF\r\nlast`\"\n",
			want: "printf '<%s>\\n' \"$(\n\twc -c <<-'EOF'\n\t\tEOF\r\n\t\tlast\n\tEOF\n)\"\n",
		},
		{
			name: "partial backquote with a continuation", lang: LangBash,
			src:  "printf '<%s>\\n' \"`wc -c <<-'EOF'\nEOF\r\n\\\n\t`\"\n",
			want: "printf '<%s>\\n' \"$(\n\twc -c <<-'EOF'\n\t\tEOF\r\n\tEOF\n)\"\n",
		},
		{
			name: "plain continuation", lang: LangAuto,
			src:      "cat <<EOF\n\\\nEOF\nprintf 'after\\n'\n",
			parseErr: "unclosed here-document",
		},
		{
			name: "partial tab line after a NUL", lang: LangBash,
			src:  "wc -c <<-'EOF'\nEOF\r\n\x00\t",
			want: "wc -c <<-'EOF'\n\tEOF\r\nEOF\n",
		},
		{
			name: "continued inner opener", lang: LangAuto,
			src:      "cat <<-OUT\n$(cat <<\"E\\\nOF\"\nbody\nEOF\n)\nOUT\n",
			printErr: "cannot reindent a multiline heredoc delimiter",
		},
		{
			name: "nested zsh continuation", lang: LangZsh,
			src:    "cat <<-A\n$(cat <<-:\n\\\n\t:\n:\n)\nA\n",
			want:   "cat <<-A\n\t$(\n\t\tcat <<-:\n\t\t\t:\n\t\t:\n\t)\nA\n",
			second: "cat <<-A\n\t$(\n\t\tcat <<-:\n\t\t:\n\t\t:\n\t)\nA\n",
		},
		{
			name: "unclosed quoted dollar", lang: LangPOSIX | LangZsh,
			src:      "cat <<\"\\$\"\nbody\n\\$\n",
			parseErr: "unclosed here-document",
		},
		{
			name: "unclosed ANSI NUL", lang: LangMirBSDKorn | LangZsh,
			src:      "cat <<$'\\0'\nbody\n\\0\n",
			parseErr: "unclosed here-document",
		},
		{
			name: "closed Zsh ANSI NUL", lang: LangZsh,
			src:  "cat <<$'\\0'\nbody\n\x00\nprintf 'after\\n'\n",
			want: "cat <<$'\\0'\nbody\n\nprintf 'after\\n'\n",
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
					if tc.parseErr != "" {
						qt.Assert(t, qt.ErrorMatches(err, ".*"+tc.parseErr+".*"))
						return ""
					}
					qt.Assert(t, qt.IsNil(err))
					var out strings.Builder
					err = printer.Print(&out, f)
					if tc.printErr != "" {
						qt.Assert(t, qt.ErrorMatches(err, ".*"+tc.printErr+".*"))
						return ""
					}
					qt.Assert(t, qt.IsNil(err))
					return out.String()
				}
				got := format(tc.src)
				qt.Check(t, qt.Equals(got, tc.want))
				if tc.parseErr == "" && tc.printErr == "" {
					second := tc.second
					if second == "" {
						second = tc.want
					}
					qt.Check(t, qt.Equals(format(got), second))
				}
			})
		}
	}
}
