//go:build linux

package syntax_test

import (
	"fmt"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

type differentialCase struct {
	name, source string
	// Optional file in typedjson/testdata/heredoc, containing a pre-fix tree.
	legacyJSON string
}

const differentialPrintf = "printf '<%s>\\n' "

func differentialCorpus() []differentialCase {
	const group = "$" + continued + continued
	const open = "$(" + continued + "("
	const fnBody = "() printf 'BODY\\n'\n"
	const eofFunction = "EOF() { printf 'EOF-RAN\\n'; }\n"
	const joinedCloser = "E" + continued + "OF\nprintf 'BETWEEN\\n'\nEOF\n"
	cases := []differentialCase{
		// sh-ast#125 and its follow-up comments, plus the review-30/30b controls.
		{"125/comment-cr-space", "echo A # x\\\r \necho B\n", ""},
		{"125/comment-cr-space-printf", "printf A # x\\\r \nprintf B\n", ""},
		{"125/split-ne", differentialPrintf + open + "1 !" + continued + "= 2))\n", ""},
		{"125/compact-ne", differentialPrintf + "$((1 !" + continued + "= 2))\n", ""},
		{"125/heredoc-dollar-span", "cat <<\"$" + continued + "[x]\"\nbody\n$[x]\n", ""},
		{"125/heredoc-multibyte-dollar-span", "cat <<\"界$" + continued + "[x]\"\nbody\n界$[x]\n", ""},
		{"125/split-closer", differentialPrintf + "\"$((1)" + continued + ")\"\n", ""},
		{"125/fallback-quote-comment", "$((printf one # ' ))\n); printf two)\n", ""},
		{"125/parameter-rc-compact", differentialPrintf + "\"${^^#-A}\"\n", ""},
		{"125/parameter-rc-continued", differentialPrintf + "\"${^" + continued + "^#-A}\"\n", ""},
		{"125/parameter-arith-length", differentialPrintf + "\"${" + continued + "#$((1+1))}\"\n", ""},
		{"125/parameter-wild-length", differentialPrintf + "\"${" + continued + "#*+A}\"\n", ""},
		{"125/parameter-double-hash", "set -- 1 2; " + differentialPrintf + "\"${##X}\"\n", ""},
		{"125/parameter-continued-colon", differentialPrintf + "\"${missing:" + continued + "-X}\"\n", ""},

		// sh-ast#128. Keep CR, NUL, tabs and missing final LF in string escapes.
		{"128/bash-eof-warning", "cat <<'EOF'\nEOF\r\nlast", "base-bash-eof"},
		{"128/partial-backquote", differentialPrintf + "\"\x60wc -c <<-'EOF'\nEOF\r\nlast\x60\"\n", ""},
		{"128/partial-json", "cat <<'EOF'\nEOF\r\nlast", "base-posix-nul-eof"},
		{"128/plain-continuation-before-closer", "cat <<EOF\n" + continued + "EOF\nprintf 'after\\n'\n", ""},
		{"128/partial-tab-with-nul", "wc -c <<-'EOF'\nEOF\r\n\x00\t", ""},
		{"128/partial-backquote-tab", differentialPrintf + "\"\x60wc -c <<-'EOF'\nEOF\r\n" + continued + "\t\x60\"\n", ""},
		{"128/legacy-dollar", "cat <<\"\\$\"\nbody\n\\$\n$\nprintf \"after\\n\"\n", "base-legacy-dollar"},
		{"128/older-legacy-dollar", "cat <<\"\\$\"\nbody\n\\$\n$\nprintf \"after\\n\"\n", "old-legacy-dollar"},
		{"128/legacy-question", "cat <<$'\\?'\nbody\n\\?\n?\nprintf 'after\\n'\n", "base-legacy-question"},
		{"128/older-legacy-question", "cat <<$'\\?'\nbody\n\\?\n?\nprintf 'after\\n'\n", "old-legacy-question"},
		{"128/continued-inner-delimiter", "cat <<-OUT\n$(cat <<\"E" + continued + "OF\"\nbody\nEOF\n)\nOUT\n", ""},
		{"128/nested-tab-closer", "cat <<-A\n$(cat <<-:\n" + continued + "\t:\n:\n)\nA\n", ""},
		{"128/legacy-01", "cat <<'\x01'\nbody\n\x01\n", "old-01"},
		{"128/legacy-7f", "cat <<'\x7f'\nbody\n\x7f\n", "old-7f"},
		{"128/eof-dollar", "cat <<\"\\$\"\nbody\n\\$\n", ""},
		{"128/eof-nul-escape", "cat <<$'\\0'\nbody\n\\0\n", ""},
		{"128/legacy-eof-tab", "cat <<-'E'\nE\r\n\t", "base-posix-tab-eof"},
		{"128/continued-body-tab", "cat <<EOF\n" + continued + "\tEOF\nprintf 'data\\n'\nEOF\n", ""},
		{"128/crlf-opener", "cat <<'EOF'\r\nbody\r\nEOF\r\nprintf 'after\\n'\n", ""},
		{"128/crlf-unquoted-opener", "cat <<EOF\r\nbody\r\nEOF\r\nprintf 'after\\n'\n", ""},
		{"128/crlf-continuation-opener", "cat <<EOF\\\r\nbody\r\nEOF\r\nprintf 'after\\n'\n", ""},
		{"128/crlf-comment-opener", "cat <<'EOF' # comment\r\nbody\r\nEOF\r\nprintf 'after\\n'\n", ""},
		{"128/partial-backquote-cr", differentialPrintf + "\"\x60cat <<''\r\nbody\n\n\x60\"\n", ""},
		{"128/partial-backquote-comment", differentialPrintf + "\"\x60cat <<'EOF' # note\r\nEOF\r\nlastEOF\n\x60\"\n", ""},

		// #133's date output is stubbed so the six argv fields are reproducible.
		{"133/date-arguments", "date() { printf '%s\\n' 'Thu Dec  3 12:00:00 UTC 2026'; }\nf() { printf 'f called with %d args:' \"$#\"; printf ' <%s>' \"$@\"; echo; }\nf " + group + "((date))\necho after\n", ""},
		{"133/set-empty", "set -- " + group + "((1+2))\nprintf '%s\\n' \"$#\"\n", ""},
		{"133/empty-group-function", "f p/" + group + "()/end\n", ""},
		{"133/split-arithmetic", differentialPrintf + "\"" + open + "1+2))\"\n", ""},
		{"133/split-arithmetic-argument", "f() { printf '%s\\n' \"$@\"; }\nf " + open + "1+2))\n", ""},
		{"133/same-line-comment", differentialPrintf + group + "(printf ok # tail)\n", ""},

		// #135 and #137. Print which function actually ran to expose changes
		// in the placement of both the declaration and its body.
		{"135/default-printer-dollar", "f() { printf 'F-CALLED\\n'; }\nf p/" + group + "()/end\nprintf 'AFTER\\n'\n", ""},
		{"135/standalone-equals", "function f = () { printf 'BODY\\n'; }\nf\n", ""},
		{"135/escaped-tab", "function f p/\\\t () { printf 'BODY\\n'; }\nf\n", ""},
		{"137/raw-dollar-brace-body", "function p/$ { printf 'BODY\\n'; }\n'p/$'\n", ""},
		{"137/continued-header", "function f " + continued + "p/$ () { printf 'BODY\\n'; }\n" + functionBoundaryProbe, ""},
		{"137/physical-header", "function f \np/$ () { printf 'BODY\\n'; }\n" + functionBoundaryProbe, ""},
		{"137/semicolon-before-parens", "function b$ a;() { printf 'BODY\\n'; }\na\n", ""},

		// sh-ast#138 and review-30.
		{"138/group-argv0", "printf '%s\\n' " + group + "((\"$" + continued + "(printf printf)\" INNER))\n", ""},
		{"138/ansi-closer", "cat <<$'\\cA\\q'\nbody\ncA\\q\nprintf 'FAKE\\n'\ncAq\nprintf 'REAL\\n'\n", ""},
		{"138/ansi-closer-no-lookalike", "cat <<$'\\cA\\q'\nbody\ncAq\nprintf 'REAL\\n'\n", ""},
		{"138/nested-command-length", differentialPrintf + "${" + continued + "#$" + continued + "(printf X)}\n", ""},
		{"138/quoted-function-name", "f \"quoted\" " + group + fnBody + "quoted\n", ""},
		{"138/escaped-function-name", "f a\\ b " + group + fnBody + "'a b'\n", ""},
		{"138/multibyte-function-name", "f 'é'\" name\" " + group + fnBody + "'é name'\n", ""},
		{"138/keyword-function-name", "function f 'é name' " + group + fnBody + "'é name'\n", ""},
		{"138/ansi-tab-function-name", "f $'a\\tb' " + group + fnBody + "$'a\\tb'\n", ""},
		{"138/empty-function-name", "f \"\" " + group + fnBody + "''\n", ""},
		{"138/empty-ansi-eof", "cat <<$'\\0'\nlast", ""},
		{"138/empty-ansi-final-lf", "cat <<$'\\0'\nlast\n", ""},
		{"138/control-before-unicode", "cat <<$'\\C-\\u0041'\n\x01\nA\nprintf 'AFTER\\n'\n", ""},
		{"138/group-arithmetic-opener", differentialPrintf + group + "(printf %s \"$(" + continued + continued + "(1+2))\")\n", ""},
		{"138/group-arithmetic-closer", differentialPrintf + group + "(printf %s \"$" + continued + "((1+2)" + continued + ")\")\n", ""},
		{"138/arithmetic-length-opener", differentialPrintf + "${#$" + continued + "(" + continued + "(1+2))}\n", ""},
		{"138/arithmetic-length-expression", differentialPrintf + "${#$" + continued + "(((1+2)))}\n", ""},
		{"138/nested-bracket-length", differentialPrintf + "${" + continued + "#$" + continued + "[1+2]}\n", ""},
		{"138/nested-param-length", differentialPrintf + "${" + continued + "#$" + continued + "{missing:-XX}}\n", ""},
		{"138/nested-group-length", differentialPrintf + "${" + continued + "#" + group + "((printf X))}\n", ""},
		{"138/group-command-fallback", differentialPrintf + group + "(printf %s \"$((" + continued + "printf X); printf Y)\")\n", ""},

		// sh-ast#141 and review-30b.
		{"141/brace-function-name", "f a{b,c} " + group + fnBody + "ab\nac\n", ""},
		{"141/glob-function-name", ": > ab\nf a* " + group + fnBody + "ab\n", ""},
		{"141/tilde-function-name", "HOME=/differential-home\nf ~ " + group + fnBody + "\"$HOME\"\n", ""},
		{"141/tab-stripping-joined-closer", eofFunction + "cat <<-EOF\n" + joinedCloser, ""},
		{"141/plain-joined-closer-control", eofFunction + "cat <<EOF\n" + joinedCloser, ""},
		{"141/split-le", differentialPrintf + "\"" + open + "1 <" + continued + "= 2))\"\n", ""},
		{"141/split-eq", differentialPrintf + "\"" + open + "1 =" + continued + "= 1))\"\n", ""},
		{"141/split-power", differentialPrintf + "\"" + open + "2 *" + continued + "* 3))\"\n", ""},
		{"141/split-ne-control", differentialPrintf + "\"" + open + "1 !" + continued + "= 2))\"\n", ""},
		{"141/group-semicolon", differentialPrintf + "\"$( : " + group + "( :; printf Y))\"\n", ""},
		{"141/computed-function-name", "f \"$(printf made)\" " + group + fnBody + "made\n", ""},

		// Additional review-30b release and parity probes.
		{"review-30b/wrapper-assignment", "env() { [ \"$1\" = A=x ] && [ \"$2\" = true ]; }\nenv A=\"$(\n\nprintf x)\" true\n", ""},
		{"review-30b/compact-arithmetic", "printf %s \"$((1+2))\"\n", ""},
		{"review-30b/split-closer-arithmetic", "printf %s \"$((1+2)" + continued + ")\"\n", ""},
		{"review-30b/split-closer-command", "printf %s \"$((printf X)" + continued + ")\"\n", ""},
		{"review-30b/multibyte-tab-closer", "cat <<-'界'\n\tbody\n\t界\nprintf 'after\\n'\n", ""},
		{"review-30b/empty-delimiter", "cat <<-''\n\t\n", ""},
		{"review-30b/empty-closer-at-eof", "cat <<-''\n\t", ""},
		{"review-30b/literal-cr-closer", "cat <<'EOF\r'\nbody\nEOF\r\n", ""},
		{"127/bare-cr-words", differentialPrintf + "p/a\r/q \r \r#c x\r;\n", ""},
		{"127/bare-cr-before-newline", differentialPrintf + "a\r;\nx=b\r; " + differentialPrintf + "\"$x\"\n", ""},
		{"review-30b/continued-plain-closer", "cat <<EOF\nbody\nE" + continued + "OF\n", ""},
		{"review-30b/ordinary-redirect", ": > ordinary\n", ""},
		{"review-30b/unquoted-eof-crlf", "cat <<EOF\nEOF\r\n", ""},
		{"review-30b/unquoted-eof-lf", "cat <<EOF\nlast", ""},
		{"review-30b/unclosed-zsh-nul", "cat <<$'\\0'\nbody\n\n: TAIL\n", ""},
		{"review-30b/closed-zsh-nul", "cat <<$'\\0'\nbody\n\x00\n: TAIL\n", ""},
	}
	for _, tail := range []struct{ name, source string }{
		{"command", "(printf INNER)"}, {"arithmetic", "((1+2))"},
		{"bracket", "[1+2]"}, {"parameter", "{v:-INNER}"},
	} {
		cases = append(cases, differentialCase{"138/group-" + tail.name,
			"printf '%s\\n' " + group + "((printf %s \"$" + continued + tail.source + "\"))\n", ""})
		// The older continuation probe varied the count around the one-LF
		// threshold, inside and outside double quotes.
		for n := 1; n <= 3; n++ {
			for _, quote := range []string{"", "\""} {
				name := fmt.Sprintf("133/dollar-%s-%d", tail.name, n)
				if quote != "" {
					name += "-quoted"
				}
				cases = append(cases, differentialCase{name,
					differentialPrintf + quote + "$" + strings.Repeat(continued, n) + tail.source + quote + "\n", ""})
			}
		}
	}
	return append(cases, differentialArithmeticCorpus()...)
}

const functionBoundaryProbe = "command -v 'p/$' >/dev/null && printf 'DEFINED\\n'\nf\n'p/$'\n"

func checkDifferentialFacts(name string, lang syntax.LangVariant, tree *syntax.File, check func(stage, want, got string)) {
	switch name {
	case "125/heredoc-dollar-span", "125/heredoc-multibyte-dollar-span":
		want, value := "8", "$"
		if name == "125/heredoc-multibyte-dollar-span" {
			want, value = "11", "界$"
		}
		got := "missing"
		syntax.Walk(tree, func(node syntax.Node) bool {
			if lit, ok := node.(*syntax.Lit); ok && lit.Value == value {
				got = fmt.Sprint(lit.End().Offset())
			}
			return true
		})
		check("ast/delimiter-literal-end", want, got)
	case "133/split-arithmetic", "133/split-arithmetic-argument", "review-30b/compact-arithmetic", "review-30b/split-closer-arithmetic":
		got := "missing"
		syntax.Walk(tree, func(node syntax.Node) bool {
			switch node := node.(type) {
			case *syntax.ArithmExp:
				got = "arithmetic"
				if node.RightEnd.IsValid() {
					got += fmt.Sprintf(" ending at %d", node.RightEnd.Offset())
				}
			case *syntax.CmdSubst:
				got = "command substitution"
			}
			return true
		})
		want := "arithmetic"
		if name == "review-30b/split-closer-arithmetic" {
			want = "arithmetic ending at 21"
			if lang == syntax.LangZsh {
				want = "command substitution"
			}
		}
		check("ast/arithmetic", want, got)
	case "138/group-argv0", "138/nested-command-length":
		if lang != syntax.LangZsh {
			return
		}
		if name == "138/group-argv0" {
			var count int
			syntax.Walk(tree, func(node syntax.Node) bool {
				if _, ok := node.(*syntax.CmdSubst); ok {
					count++
				}
				return true
			})
			check("ast/command-substitutions", "2", fmt.Sprint(count))
			return
		}
		got := "missing"
		syntax.Walk(tree, func(node syntax.Node) bool {
			if param, ok := node.(*syntax.ParamExp); ok && param.Length {
				got = fmt.Sprintf("%T", param.NestedParam)
			}
			return true
		})
		check("ast/nested-length-operand", "*syntax.CmdSubst", got)
	case "128/bash-eof-warning", "138/ansi-closer", "141/tab-stripping-joined-closer", "141/plain-joined-closer-control":
		var want string
		switch name {
		case "128/bash-eof-warning":
			want = "missing"
		case "138/ansi-closer":
			if lang != syntax.LangZsh {
				return
			}
			want = "[41,44)"
		case "141/tab-stripping-joined-closer", "141/plain-joined-closer-control":
			want = "[41,46)"
			if name == "141/plain-joined-closer-control" {
				want = "[40,45)"
			}
			if lang == syntax.LangPOSIX {
				want = "[66,69)"
				if name == "141/plain-joined-closer-control" {
					want = "[65,68)"
				}
			}
		}
		got := "missing"
		syntax.Walk(tree, func(node syntax.Node) bool {
			if redir, ok := node.(*syntax.Redirect); ok {
				switch {
				case redir.ClosePos.IsValid() && redir.CloseEnd.IsValid():
					got = fmt.Sprintf("[%d,%d)", redir.ClosePos.Offset(), redir.CloseEnd.Offset())
				case redir.ClosePos.IsValid():
					got = fmt.Sprintf("[%d,invalid)", redir.ClosePos.Offset())
				case redir.CloseEnd.IsValid():
					got = fmt.Sprintf("[invalid,%d)", redir.CloseEnd.Offset())
				}
			}
			return true
		})
		check("ast/heredoc-closer", want, got)
	case "138/quoted-function-name", "138/escaped-function-name", "138/multibyte-function-name",
		"141/brace-function-name", "141/glob-function-name", "141/tilde-function-name", "141/computed-function-name":
		if lang != syntax.LangZsh {
			return
		}
		// Zsh expands these names when it executes the declaration. Their
		// literal slots stay nil, while the printer preserves the name words.
		const expanding = "<expanding>"
		names := map[string][]string{
			"138/quoted-function-name":    {"f", "quoted", "$"},
			"138/escaped-function-name":   {"f", "a b", "$"},
			"138/multibyte-function-name": {"f", "é name", "$"},
			"141/brace-function-name":     {"f", expanding, "$"},
			"141/glob-function-name":      {"f", expanding, "$"},
			"141/tilde-function-name":     {"f", expanding, "$"},
			"141/computed-function-name":  {"f", expanding, "$"},
		}
		var got []string
		syntax.Walk(tree, func(node syntax.Node) bool {
			if decl, ok := node.(*syntax.FuncDecl); ok {
				if decl.Name != nil {
					got = append(got, decl.Name.Value)
				}
				for _, name := range decl.Names {
					if name == nil {
						got = append(got, expanding)
					} else {
						got = append(got, name.Value)
					}
				}
			}
			return true
		})
		check("ast/function-names", fmt.Sprintf("%q", names[name]), fmt.Sprintf("%q", got))
	}
}

func differentialArithmeticCorpus() []differentialCase {
	// Keep the arithmetic job's opener, quoting and lexer-context matrix.
	bodies := []struct{ name, text string }{
		{"sum", "1+2))"},
		{"inequality", "1 !\\\n= 2))"},
		{"nested-parens", "1+(2*3)))"},
		{"nested-expansion", "$((1+2))+3))"},
		{"nested-split", "$(\\\n(1+2))+3))"},
		{"left-shift", "4<<2))"},
		{"split-closer", "1)\\\n)"},
		{"multiple-closer-continuations", "1)\\\n\\\n)tail"},
		{"separated-closer", "printf first) )"},
		{"fallback", "printf first); printf second)"},
		{"adjacent-closer", "printf first))"},
		{"comment-with-closers", "printf first # ))\n); printf second)"},
		{"comment-before-adjacent-closers", "printf first # )\n));"},
		{"comment-with-quote-and-closers", "printf one # ' ))\n); printf two)"},
		{"comment-with-opener", "printf first # (\n); printf second)"},
		{"comment-with-quote", "printf first # '\n); printf second)"},
		{"single-quoted-closers", "printf 'a))'; printf one); printf second)"},
		{"double-quoted-closers", "printf \"a))\"; printf one); printf second)"},
		{"single-quoted-opener", "printf %s '('))"},
		{"balanced-quote", "printf \"a(b)\"; printf one); printf second)"},
		{"backquotes", "printf '%s' `printf ')'`); printf second)"},
		{"backquotes-at-adjacent-closers", "printf '%s' `printf ')'`));"},
		{"heredoc-with-closers", "cat <<'END'\n))\nEND\n); printf second)"},
		{"heredoc-with-opener", "cat <<'END'\n(\nEND\n); printf second)"},
		{"case-pattern", "case x in x) printf first;; esac); printf second)"},
		{"tilde-assignment", "a=~~~~~~~~1; printf %s \"$a\"); printf second)"},
		{"leading-continuation", "\\\nprintf first); printf second)"},
		{"continuation-inside-argument", "printf fir\\\nst); printf second)"},
		{"continuation-before-separated-closers", "printf fir\\\nst) )"},
		{"two-continuations-inside-arguments", "printf fir\\\nst; printf ta\\\nil); printf second)"},
		{"ordinary-newline-in-fallback", "\nprintf first); printf second)"},
		{"fallback-with-parenthesized-case-pattern", "case x in (x) printf first;; esac); printf second)"},
		{"arithmetic-with-ordinary-command", "$(printf 4) + 3))"},
		{"arithmetic-with-parameter-operand", "${a:-4} + 3))"},
		{"backquote-and-nested-arithmetic", "`printf %s $((1+2))` + 4))"},
		{"multiline-printed-subshell", "printf first; printf '\\n'\"$((1 + 2))\") )"},
	}
	openers := []struct{ name, text string }{
		{"compact", "$(("},
		{"split", "$(" + continued + "("},
		{"split-twice", "$(" + continued + continued + "("},
		{"both-sites", "$" + continued + "(" + continued + "("},
		{"spaced-control", "$( ("},
	}
	var cases []differentialCase
	for _, body := range bodies {
		for _, opener := range openers {
			name := "arith/" + body.name + "-" + opener.name
			source := opener.text + body.text
			cases = append(cases,
				differentialCase{name, differentialPrintf + source + "\n", ""},
				differentialCase{name + "-quoted", differentialPrintf + "\"" + source + "\"\n", ""})
		}
	}
	return append(cases,
		differentialCase{"arith/parameter-operand-with-comment", "x=ok; printf '<%s>\\n' \"${x:+$(\\\n(printf first # ))\n); printf second)}\"\n", ""},
		differentialCase{"arith/heredoc-arithmetic", "cat <<EOF\n$((1)\\\n)\nEOF\n", ""},
		differentialCase{"arith/heredoc-continued-opener", "cat <<EOF\n$(\\\n(1+2))\nEOF\n", ""},
		differentialCase{"arith/fallback-inside-arithmetic", "echo $(( $((printf 1); printf 2 # kept\n) + 0 ))\n", ""},
		differentialCase{"arith/fallback-inside-command-and-arithmetic", "echo $(( $(echo \"$((printf 1); printf 2)\") + 0 ))\n", ""},
		differentialCase{"arith/backquote-shields-fallback-inside-arithmetic", "echo $(( `echo \"$((printf 1); printf 2)\"` + 0 ))\n", ""},
	)
}
