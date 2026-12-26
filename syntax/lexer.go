// Copyright (c) 2016, Daniel Martí <mvdan@mvdan.cc>
// See LICENSE for licensing information

package syntax

import (
	"bytes"
	"io"
	"math/bits"
	"unicode"
	"unicode/utf8"
)

func asciiLetter[T rune | byte](r T) bool {
	return ('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z')
}

func asciiDigit[T rune | byte](r T) bool {
	return r >= '0' && r <= '9'
}

// bytes that form or start a token
func regOps(r rune) bool {
	switch r {
	case ';', '"', '\'', '(', ')', '$', '|', '&', '>', '<', '`':
		return true
	}
	return false
}

// tokenize these inside parameter expansions
func paramOps(r rune) bool {
	switch r {
	case '}', '#', '!', ':', '-', '+', '=', '?', '%', '[', ']', '/', '^',
		',', '@', '*':
		return true
	}
	return false
}

// tokenize these inside arithmetic expansions
func arithmOps(r rune) bool {
	switch r {
	case '+', '-', '!', '~', '*', '/', '%', '(', ')', '^', '<', '>', ':', '=',
		',', '?', '|', '&', '[', ']', '#', '.':
		return true
	}
	return false
}

func bquoteEscaped(b byte) bool {
	switch b {
	case '$', '`', '\\':
		return true
	}
	return false
}

func (p *Parser) backquoteEscapeLimit(depth int) int {
	if !p.zshSubscript {
		return depth
	}
	// Each enclosing backquote pair removes one layer of quoting. The
	// innermost backtick needs one more backslash than twice the previous
	// layer's count. Saturate at the largest run a reader can supply.
	return int((uint(1) << min(depth, bits.UintSize-1)) - 1)
}

func dquoteEscaped(b byte) bool {
	switch b {
	case '$', '`', '"', '\\':
		return true
	}
	return false
}

// Sentinel rune values used by [Parser.rune]. They are above [utf8.MaxRune]
// so that they can never collide with runes decoded from the input.
const (
	runeEOF rune = utf8.MaxRune + 1 // the input ran out, or we stopped early
	escNewl rune = utf8.MaxRune + 2 // an escaped newline, "\\\n"
)

func (p *Parser) rune() rune {
	p.lineStart = p.r == '\n'
	if p.lineStart || p.r == escNewl {
		// p.r instead of b so that newline
		// character positions don't have col 0.
		p.line++
		p.col = 0
	}
	p.col += int64(p.w)
	p.crlf = false
	bquotes := 0
retry:
	if p.bsp >= uint(len(p.bs)) && p.fill() == 0 {
		if len(p.bs) == 0 {
			// Necessary for the last position to be correct.
			// TODO: this is not exactly intuitive; figure out a better way.
			p.bsp = 1
		}
		p.r = runeEOF
		p.w = 1
		return p.r
	}
	if b := p.bs[p.bsp]; b < utf8.RuneSelf {
		p.bsp++
		switch b {
		case '\x00':
			// Zsh preserves NULs in here-document data and delimiters.
			if p.lang != LangZsh || !p.inHeredocBody() &&
				p.quote != hdocWord && (p.quote != dblQuotes || !p.forbidNested) {
				p.col++
				goto retry
			}
		case '\r':
			p.readCRs++
			// Keep an escaped CR and the CR of a literal heredoc delimiter.
			if p.r != '\\' && p.peek() == '\n' && !p.inHeredocBody() {
				p.crlf = true
				if p.litBs != nil && p.litKeepCR {
					p.litBs = append(p.litBs, '\r')
				}
				p.col++
				goto retry
			}
			// Peeking may have hit EOF; see the TODO for backslashes below.
			p.readEOF = false
		case '\\':
			quoteLimit := p.backquoteEscapeLimit(p.openBquotes)
			// Backquotes remove an unescaped backslash-newline before
			// parsing their contents, even inside a quoted heredoc.
			if bquotes < quoteLimit && p.peek() == '\n' {
				p.bsp++
				p.line++
				p.col = 1
				bquotes = 0
				goto retry
			}
			if p.r == '\\' {
			} else if p.peek() == '\n' {
				p.bsp++
				p.w, p.r = 1, escNewl
				return escNewl
			}
			// TODO: why is this necessary to ensure correct position info?
			p.readEOF = false
			if p.openBquotes > 0 && p.bsp < uint(len(p.bs)) &&
				((bquotes < quoteLimit && bquoteEscaped(p.bs[p.bsp])) ||
					// Backquotes within double quotes also escape double quotes.
					(bquotes < p.backquoteEscapeLimit(p.openBquoteDbls) && p.bs[p.bsp] == '"')) {
				// Remove the escape layer before tokenizing the command body.
				bquotes++
				p.col++
				goto retry
			}
		}
		if b == '`' {
			p.lastBquoteEsc = bquotes
			if p.zshSubscript {
				p.lastBquoteEsc = bits.TrailingZeros(uint(bquotes) + 1)
			}
		}
		if p.litBs != nil {
			p.litBs = append(p.litBs, b)
		}
		p.w, p.r = 1, rune(b)
		return p.r
	}
decodeRune:
	var w int
	p.r, w = utf8.DecodeRune(p.bs[p.bsp:])
	if p.r == utf8.RuneError && !utf8.FullRune(p.bs[p.bsp:]) {
		// we need more bytes to read a full non-ascii rune
		if p.fill() > 0 {
			goto decodeRune
		}
	}
	if p.litBs != nil {
		p.litBs = append(p.litBs, p.bs[p.bsp:p.bsp+uint(w)]...)
	}
	p.bsp += uint(w)
	if p.r == utf8.RuneError && w == 1 {
		p.posErr(p.nextPos(), "invalid UTF-8 encoding")
	}
	p.w = w
	return p.r
}

func (p *Parser) skipEscNewl() rune {
	for p.r == escNewl {
		p.rune()
	}
	return p.r
}

// In a heredoc body CR is data, including on a potential closing line.
func (p *Parser) inHeredocBody() bool {
	return !p.parsingDoc && p.quote&(hdocBody|hdocBodyTabs) != 0 &&
		len(p.hdocStops) > 0 && p.hdocStops[len(p.hdocStops)-1] != nil
}

// fill reads more bytes from the input src into readBuf.
// Any bytes that had not yet been used at the end of the buffer
// are slid into the beginning of the buffer.
// The number of read bytes is returned, which is at least one
// unless a read error occurred, such as [io.EOF].
func (p *Parser) fill() (n int) {
	if p.readEOF || p.r == runeEOF {
		// If the reader already gave us [io.EOF], do not try again.
		// If we decided to stop for any reason, do not bother reading either.
		return 0
	}
	if p.parens != nil {
		return p.fillParenLookahead()
	}
	p.offs += int64(p.bsp)
	left := len(p.bs) - int(p.bsp)
	copy(p.readBuf[:left], p.readBuf[p.bsp:])
readAgain:
	n, err := 0, p.readErr
	if err == nil {
		n, err = p.src.Read(p.readBuf[left:])
		p.readErr = err
		if err == io.EOF {
			p.readEOF = true
		}
	}
	if n == 0 {
		if err == nil {
			goto readAgain
		}
		// don't use p.errPass as we don't want to overwrite p.tok
		if err != io.EOF {
			p.err = err
		}
		if left > 0 {
			p.bs = p.readBuf[:left]
		} else {
			p.bs = nil
		}
	} else {
		p.bs = p.readBuf[:left+n]
	}
	p.bsp = 0
	return n
}

func (p *Parser) nextKeepSpaces() {
	r := p.r
	if p.quote != hdocBody && p.quote != hdocBodyTabs && p.quote != zshSubPattern {
		r = p.skipEscNewl()
	}
	p.pos = p.nextPos()
	switch p.quote {
	case runeByRune:
		p.tok = illegalTok
	case zshSubPattern:
		switch {
		case p.zshSubWordPart(r):
			p.tok = p.regToken(r)
		case p.zshSubDelimiter(r):
			p.tok = p.arithmToken(r)
		default:
			p.advanceLitZshSubPattern(r)
		}
	case dblQuotes:
		switch r {
		case '"':
			p.tok = p.dqToken(r)
		case '`', '$':
			if !p.forbidNested {
				p.tok = p.dqToken(r)
				break
			}
			fallthrough
		default:
			p.advanceLitDquote(r)
		}
	case hdocBody, hdocBodyTabs:
		switch r {
		case '`', '$':
			p.tok = p.dqToken(r)
		default:
			p.advanceLitHdoc(r)
		}
	case paramExpRepl:
		if r == '/' {
			p.rune()
			p.tok = slash
			break
		}
		fallthrough
	case paramExpExp:
		switch r {
		case '}':
			p.tok = p.paramToken(r)
		case '`', '"', '$', '\'':
			p.tok = p.regToken(r)
		default:
			p.advanceLitOther(r)
		}
	}
	if p.err != nil {
		p.tok = _EOF
	}
}

func (p *Parser) keepQuotedCR() bool {
	return p.quote == dblQuotes || p.paramExpKeepCR && p.quote&(paramExpExp|paramExpRepl) != 0
}

// scanningHeredocWord excludes the lookahead token when a blank has
// already separated it from the delimiter.
func (p *Parser) scanningHeredocWord() bool {
	return p.quote == hdocWord && (!p.spaced || p.tok == hdoc || p.tok == dashHdoc)
}

// next advances past comments without consuming one native stack frame per
// comment. Each nextToken step retains the original token and reader behavior.
func (p *Parser) next() {
	if lookahead := p.zshFuncLookahead; lookahead.tok != illegalTok {
		p.zshFuncLookahead.tok = illegalTok
		if p.err == nil {
			p.pos, p.tok, p.r, p.spaced = lookahead.pos, lookahead.tok, lookahead.r, false
			return
		}
	}
	comments := false
	for p.nextToken() {
		comments = true
	}
	// The recursive implementation normalized errors when each comment frame
	// returned, even if the terminal step took an early return. One identical
	// assignment preserves that behavior without retaining those frames.
	if comments && p.err != nil {
		p.tok = _EOF
	}
}

// nextToken reports whether it consumed a comment instead of producing the
// next token. Lexer state stays on Parser; no local value survives a comment.
func (p *Parser) nextToken() bool {
	if p.r == runeEOF {
		p.tok = _EOF
		return false
	}
	if p.quote == parenProbe {
		p.nextParenProbe()
		return false
	}
	p.spaced = false
	if p.quote&allKeepSpaces != 0 {
		p.nextKeepSpaces()
		return false
	}
	r := p.r
skipSpace:
	for {
		switch r {
		case runeEOF:
			p.tok = _EOF
			return false
		case ' ', '\t', '\r', escNewl:
			if r == '\r' && p.quote&allArithmExpr == 0 {
				// The CR of a CRLF line ending never gets here. Any other
				// CR is an ordinary word character in every shell.
				break skipSpace
			}
			p.spaced = p.spaced || r != escNewl
			r = p.rune()
		case '\n':
			if p.crlf && !p.spaced && p.quote == hdocWord &&
				(p.tok == sglQuote || p.tok == dollSglQuote || p.tok == dblQuote) {
				p.pos = p.quotedPos()
				p.crlf = false
				p.tok, p.val = _LitWord, "\r"
				return false
			}
			if p.tok == _Newl {
				// merge consecutive newline tokens
				r = p.rune()
				continue
			}
			p.spaced = true
			p.tok = _Newl
			if p.quote != hdocWord && len(p.heredocs) > p.buriedHdocs {
				p.doHeredocs()
			}
			return false
		default:
			break skipSpace
		}
	}
	if p.stopAt != nil && (p.spaced || p.tok == illegalTok || p.stopToken()) {
		// Note that the buffer may have been refilled since we read r,
		// such as when peeking at the byte which follows a backslash,
		// in which case r's bytes are gone and we cannot match on them.
		w := uint(utf8.RuneLen(r))
		if p.bsp >= w && bytes.HasPrefix(p.bs[p.bsp-w:], p.stopAt) {
			p.r = runeEOF
			p.w = 1
			p.tok = _EOF
			return false
		}
	}
	p.pos = p.nextPos()
	switch {
	case p.quote&allRegTokens != 0:
		switch r {
		case ';', '"', '\'', '(', ')', '$', '|', '&', '>', '<', '`':
			if r == '<' && p.lang.in(LangZsh) && p.zshNumRange() {
				p.advanceLitNone(r)
				return false
			}
			p.tok = p.regToken(r)
			if p.zshGroup {
				switch p.tok {
				case cmdIn, cmdOut: // parse the process substitution normally
				default:
					if r == ';' || r == '&' || r == '<' || r == '>' || p.tok == orAnd {
						p.posErr(p.pos, "%#q terminates a Zsh parenthesized word", p.tok)
					}
				}
			}
		case '#':
			// If we're parsing $foo#bar, ${foo}#bar, 'foo'#bar, or "foo"#bar,
			// #bar is a continuation of the same word, not a comment.
			// The same applies inside [[ ]] tests, where '#' has no comment meaning.
			continuingHdoc := p.quote == hdocWord && p.tok != hdoc && p.tok != dashHdoc
			if !p.spaced && (p.quote == unquotedWordCont || p.quote == testExpr || continuingHdoc) {
				p.advanceLitNone(r)
				return false
			}
			r = p.rune()
			p.newLit(r)
		runeLoop:
			for {
				switch r {
				case '\n', runeEOF:
					break runeLoop
				case escNewl:
					p.litBs = append(p.litBs, '\\', '\n')
					break runeLoop
				case '`':
					if p.backquoteEnd() {
						break runeLoop
					}
				}
				r = p.rune()
			}
			if p.keepComments {
				text := p.endLit()
				p.keepCRs(text)
				*p.curComs = append(*p.curComs, Comment{Hash: p.pos, Text: text})
			} else {
				p.litBs = nil
			}
			p.crlf = false
			return true
		case '[':
			// `[` only starts an `[idx]=val` element when it begins a new word;
			// otherwise it continues a glob like `foo[0-9]`.
			if p.quote == arrayElems && (p.spaced || p.tok == leftParen || p.tok == _Newl) {
				p.rune()
				p.tok = leftBrack
			} else {
				p.advanceLitNone(r)
			}
		case '=':
			if p.peek() == '(' {
				p.tok = p.regToken(r)
			} else if p.quote == arrayElems {
				p.rune()
				p.tok = assgn
			} else {
				p.advanceLitNone(r)
			}
		case '?', '*', '+', '@', '!':
			if p.extendedGlob() {
				switch r {
				case '?':
					p.tok = globQuest
				case '*':
					p.tok = globStar
				case '+':
					p.tok = globPlus
				case '@':
					p.tok = globAt
				case '!':
					p.tok = globExcl
				}
				p.rune()
				p.rune()
			} else {
				p.advanceLitNone(r)
			}
		default:
			p.advanceLitNone(r)
		}
	case p.quote == paramExpArithm && r == '#':
		// '#' is mksh's unsigned prefix, which only [ArithmExp] and [ArithmCmd]
		// can represent, so in a subscript it starts a literal instead;
		// it can be part of an associative array key, like in ${args[cmd,#]}.
		p.advanceLitOther(r)
	case p.quote&allArithmExpr != 0 && arithmOps(r):
		p.tok = p.arithmToken(r)
		if p.zshGroup && !p.zshParam && (r == '&' || r == '<' || r == '>') {
			p.posErr(p.pos, "%#q terminates a Zsh parenthesized word", p.tok)
		}
	case p.quote&allParamExp != 0 && paramOps(r):
		p.tok = p.paramToken(r)
	case p.quote == testExprRegexp:
		if !p.rxFirstPart && p.spaced {
			p.quote = testExpr
			goto skipSpace
		}
		p.rxFirstPart = false
		switch r {
		case ';', '"', '\'', '$', '&', '>', '<', '`':
			p.tok = p.regToken(r)
		case ')':
			if p.rxOpenParens > 0 {
				// continuation of open paren
				p.advanceLitRe(r)
			} else {
				p.tok = rightParen
				p.quote = testExpr
				p.rune() // we are tokenizing manually
			}
		default: // including '(', '|'
			p.advanceLitRe(r)
		}
	case regOps(r):
		p.tok = p.regToken(r)
	default:
		p.advanceLitOther(r)
	}
	if p.err != nil {
		p.tok = _EOF
	}
	return false
}

// extendedGlob determines whether we're parsing a Bash extended globbing expression.
// For example, whether `*` or `@` are followed by `(` to form `@(foo)`.
func (p *Parser) extendedGlob() bool {
	if p.lang.in(LangZsh) {
		// Zsh supports Bash extended globs via the KSH_GLOB option.
		// In Bash we would parse extended globs as [ExtGlob] nodes,
		// but trying to do that in Zsh would cause ambiguity with glob qualifiers.
		// Just like glob qualifiers, parse extended globs as literals in Zsh.
		return false
	}
	if p.val == "function" {
		// We don't support e.g. `function @() { ... }` at the moment, but we could.
		return false
	}
	if p.peek() == '(' {
		// NOTE: empty pattern list is a valid globbing syntax like `@()`,
		// but we'll operate on the "likelihood" that it is a function;
		// only tokenize if its a non-empty pattern list.
		// We do this after peeking for just one byte, so that the input `echo *`
		// followed by a newline does not hang an interactive shell parser until
		// another byte is input.
		_, p2 := p.peekTwo()
		return p2 != ')'
	}
	return false
}

func (p *Parser) peek() byte {
	if int(p.bsp) >= len(p.bs) {
		p.fill()
	}
	if int(p.bsp) >= len(p.bs) {
		return utf8.RuneSelf
	}
	return p.bs[p.bsp]
}

// peekRune decodes the rune which starts skip bytes after the current one.
func (p *Parser) peekRune(skip uint) rune {
	for p.bsp+skip >= uint(len(p.bs)) || !utf8.FullRune(p.bs[p.bsp+skip:]) {
		if p.fill() == 0 {
			break
		}
	}
	if p.bsp+skip >= uint(len(p.bs)) {
		return runeEOF
	}
	r, _ := utf8.DecodeRune(p.bs[p.bsp+skip:])
	return r
}

func (p *Parser) peekTwo() (byte, byte) {
	// TODO: This should loop for slow readers, e.g. those providing one byte at
	// a time. Use a loop and test it with [testing/iotest.OneByteReader].
	if int(p.bsp+1) >= len(p.bs) {
		p.fill()
	}
	if int(p.bsp) >= len(p.bs) {
		return utf8.RuneSelf, utf8.RuneSelf
	}
	if int(p.bsp+1) >= len(p.bs) {
		return p.bs[p.bsp], utf8.RuneSelf
	}
	return p.bs[p.bsp], p.bs[p.bsp+1]
}

// heredocOpRune reads the first rune after << or <<-. The parser has
// not yet entered hdocWord, but a Zsh NUL belongs to the opening word.
func (p *Parser) heredocOpRune() rune {
	if p.lang != LangZsh {
		return p.rune()
	}
	old := p.quote
	p.quote = hdocWord
	r := p.rune()
	p.quote = old
	return r
}

func (p *Parser) regToken(r rune) token {
	switch r {
	case '=': // followed by '(' for array assignments or Zsh process substitutions
		p.rune()
		p.rune()
		return assgnParen
	case '\'':
		p.rune()
		return sglQuote
	case '"':
		p.rune()
		return dblQuote
	case '`':
		// Don't call p.rune, as we need to work out p.openBquotes to
		// properly handle backslashes in the lexer.
		return bckQuote
	case '&':
		switch p.rune() {
		case '&':
			p.rune()
			return andAnd
		case '>':
			switch p.rune() {
			case '|':
				p.rune()
				return rdrAllClob
			case '!':
				if p.lang.in(LangZsh) {
					p.rune()
					return rdrAllClob
				}
			case '>':
				switch p.rune() {
				case '|':
					p.rune()
					return appAllClob
				case '!':
					if p.lang.in(LangZsh) {
						p.rune()
						return appAllClob
					}
				}
				return appAll
			}
			return rdrAll
		case '|':
			if p.lang.in(LangZsh) {
				p.rune()
				return andPipe
			}
		case '!':
			if p.lang.in(LangZsh) {
				p.rune()
				return andBang
			}
		}
		return and
	case '|':
		switch p.rune() {
		case '|':
			p.rune()
			return orOr
		case '&':
			if !p.lang.in(langBashLike | LangMirBSDKorn | LangZsh) {
				break
			}
			p.rune()
			return orAnd
		}
		return or
	case '$':
		return p.dollarToken(false)
	case '(':
		if p.rune() == '(' && p.lang.in(langBashLike|LangMirBSDKorn|LangZsh) && p.quote != testExpr {
			p.rune()
			return dblLeftParen
		}
		return leftParen
	case ')':
		p.rune()
		return rightParen
	case ';':
		switch p.rune() {
		case ';':
			if p.rune() == '&' && p.lang.in(langBashLike) {
				p.rune()
				return dblSemiAnd
			}
			return dblSemicolon
		case '&':
			if !p.lang.in(langBashLike | LangMirBSDKorn | LangZsh) {
				break
			}
			p.rune()
			return semiAnd
		case '|':
			if !p.lang.in(LangMirBSDKorn | LangZsh) {
				break
			}
			p.rune()
			return semiOr
		}
		return semicolon
	case '<':
		switch p.rune() {
		case '<':
			switch p.heredocOpRune() {
			case '-':
				p.heredocOpRune()
				return dashHdoc
			case '<':
				p.rune()
				return wordHdoc
			}
			return hdoc
		case '>':
			p.rune()
			return rdrInOut
		case '&':
			p.rune()
			return dplIn
		case '(':
			if !p.lang.in(langBashLike | LangZsh) {
				break
			}
			p.rune()
			return cmdIn
		}
		return rdrIn
	case '>':
		switch p.rune() {
		case '>':
			switch p.rune() {
			case '|':
				p.rune()
				return appClob
			case '!':
				if p.lang.in(LangZsh) {
					p.rune()
					return appClob
				}
			case '&':
				if !p.lang.in(LangZsh) {
					break
				}
				switch p.rune() {
				case '|':
					p.rune()
					return appAllClob // >>&| is an alias for &>>|
				case '!':
					p.rune()
					return appAllClob // >>&! is an alias for &>>|
				}
				return appAll // >>& is an alias for &>>
			}
			return appOut
		case '&':
			r = p.rune()
			if p.lang.in(LangZsh) {
				switch r {
				case '|':
					p.rune()
					return rdrAllClob // >&| is an alias for &>|
				case '!':
					p.rune()
					return rdrAllClob // >&! is an alias for &>|
				}
			}
			return dplOut
		case '|':
			p.rune()
			return rdrClob
		case '!':
			if p.lang.in(LangZsh) {
				p.rune()
				return rdrClob
			}
		case '(':
			if !p.lang.in(langBashLike | LangZsh) {
				break
			}
			p.rune()
			return cmdOut
		}
		return rdrOut
	}
	panic("unreachable")
}

func (p *Parser) dqToken(r rune) token {
	switch r {
	case '"':
		p.rune()
		return dblQuote
	case '`':
		// Don't call p.rune, as we need to work out p.openBquotes to
		// properly handle backslashes in the lexer.
		return bckQuote
	case '$':
		return p.dollarToken(true)
	}
	panic("unreachable")
}

func (p *Parser) zshDoubleQuoted() bool {
	// A parenthesized word is read once before it runs as a command,
	// removing continuations before its double quotes are lexed again.
	return p.lang.in(LangZsh) && !p.zshParam && !p.zshGroupQuoted && p.quote == dblQuotes
}

func (p *Parser) dollarToken(quoted bool) token {
	// A backslash-LF pair is removed before deciding what the dollar
	// introduces. Keep p.pos at the original dollar.
	r := p.rune()
	continuedDollar := r == escNewl
	if continuedDollar && !p.zshParam {
		r = p.rune()
		multiple := r == escNewl
		r = p.skipEscNewl()
		if p.zshDoubleQuoted() {
			// Zsh recognizes these openers inside double quotes only
			// when they immediately follow the dollar.
			switch r {
			case '(', '[':
				return dollar
			case '{':
				// Zsh consumes the dollar but keeps the braces as text.
				p.pos = p.nextPos()
				if p.quote == dblQuotes {
					p.advanceLitDquote(r)
				} else {
					p.advanceLitOther(r)
				}
				return p.tok
			}
		}
		if multiple && r == '(' && !quoted && p.lang == LangZsh && !p.forbidNested && !p.zshGroupQuoted {
			// Zsh consumes only the first continuation while looking for
			// an expansion opener. The remaining continuation leaves the
			// parentheses to word lexing. Empty () can define functions;
			// a nonempty group after the dollar is expanded as a command.
			if p.peek() == ')' {
				return dollar
			}
			p.zshGroupStart = p.pos
			p.rune()
			return dollParen
		}
	}
	switch r {
	case '\'':
		if !quoted && p.lang.in(langBashLike|LangMirBSDKorn|LangZsh) {
			p.rune()
			return dollSglQuote
		}
	case '"':
		if !quoted && p.lang.in(langBashLike|LangMirBSDKorn) {
			p.rune()
			return dollDblQuote
		}
	case '{':
		p.rune()
		p.skipEscNewl()
		return dollBrace
	case '[':
		// Bracket arithmetic in a heredoc body is independent of the
		// literal spelling of a heredoc delimiter.
		if p.lang.in(langBashLike|LangZsh) && !p.zshParam && !p.forbidNested &&
			p.tok != hdoc && p.tok != dashHdoc {
			p.rune()
			return dollBrack
		}
	case '(':
		return p.dollarParen()
	}
	return dollar
}

// dollarParen consumes the first opening parenthesis and leaves any second
// one for the ambiguity probe and the chosen grammar.
func (p *Parser) dollarParen() token {
	r := p.rune()
	if r == escNewl {
		if p.lang == LangZsh && !p.zshGroupQuoted {
			// Ordinary Zsh lexing considers at most one continuation here.
			r = p.rune()
		} else {
			r = p.skipEscNewl()
		}
	}
	if r == '(' {
		return dollDblParen
	}
	return dollParen
}

func (p *Parser) paramToken(r rune) token {
	return p.paramTokenJoining(r, true)
}

func (p *Parser) paramTokenJoining(r rune, joinContinuations bool) token {
	next := func() rune {
		r := p.rune()
		if joinContinuations {
			r = p.skipEscNewl()
		}
		return r
	}
	switch r {
	case '}':
		p.rune()
		return rightBrace
	case ':':
		switch next() {
		case '+':
			p.rune()
			return colPlus
		case '-':
			p.rune()
			return colMinus
		case '?':
			p.rune()
			return colQuest
		case '=':
			p.rune()
			return colAssgn
		case '#':
			p.rune()
			return colHash
		case '|':
			p.rune()
			return colPipe
		case '*':
			p.rune()
			return colStar
		}
		return colon
	case '+':
		p.rune()
		return plus
	case '-':
		p.rune()
		return minus
	case '?':
		p.rune()
		return quest
	case '=':
		p.rune()
		return assgn
	case '%':
		if next() == '%' {
			p.rune()
			return dblPerc
		}
		return perc
	case '#':
		if next() == '#' {
			p.rune()
			return dblHash
		}
		return hash
	case '!':
		p.rune()
		return exclMark
	case ']':
		p.rune()
		return rightBrack
	case '/':
		if next() == '/' {
			p.rune()
			return dblSlash
		}
		return slash
	case '^':
		if next() == '^' {
			p.rune()
			return dblCaret
		}
		return caret
	case ',':
		if next() == ',' {
			p.rune()
			return dblComma
		}
		return comma
	case '@':
		p.rune()
		return at
	case '*':
		p.rune()
		return star

	// This func gets called by the parser in [runeByRune] mode;
	// we need to handle EOF and unexpected runes.
	case runeEOF:
		return _EOF
	default:
		return illegalTok
	}
}

func (p *Parser) arithmToken(r rune) token {
	next := func() rune {
		r := p.rune()
		// Unquoted let operands can end at a shell operator.
		if p.quote != arithmExprLet {
			r = p.skipEscNewl()
		}
		return r
	}
	switch r {
	case '!':
		p.rune()
		if p.skipEscNewl() == '=' {
			p.rune()
			return nequal
		}
		return exclMark
	case '=':
		if next() == '=' {
			p.rune()
			return equal
		}
		return assgn
	case '~':
		p.rune()
		return tilde
	case '(':
		p.rune()
		return leftParen
	case ')':
		p.rune()
		return rightParen
	case '&':
		switch p.rune() {
		case '&':
			if p.rune() == '=' && p.lang.in(LangZsh) {
				p.rune()
				return andBoolAssgn
			}
			return andAnd
		case '=':
			p.rune()
			return andAssgn
		}
		return and
	case '|':
		switch p.rune() {
		case '|':
			if p.rune() == '=' && p.lang.in(LangZsh) {
				p.rune()
				return orBoolAssgn
			}
			return orOr
		case '=':
			p.rune()
			return orAssgn
		}
		return or
	case '<':
		switch next() {
		case '<':
			if next() == '=' {
				p.rune()
				return shlAssgn
			}
			return hdoc
		case '=':
			p.rune()
			return lequal
		}
		return rdrIn
	case '>':
		switch next() {
		case '>':
			if next() == '=' {
				p.rune()
				return shrAssgn
			}
			return appOut
		case '=':
			p.rune()
			return gequal
		}
		return rdrOut
	case '+':
		switch p.rune() {
		case '+':
			p.rune()
			return addAdd
		case '=':
			p.rune()
			return addAssgn
		}
		return plus
	case '-':
		switch p.rune() {
		case '-':
			p.rune()
			return subSub
		case '=':
			p.rune()
			return subAssgn
		}
		return minus
	case '%':
		if p.rune() == '=' {
			p.rune()
			return remAssgn
		}
		return perc
	case '*':
		switch next() {
		case '*':
			if next() == '=' && p.lang.in(LangZsh) {
				p.rune()
				return powAssgn
			}
			return power
		case '=':
			p.rune()
			return mulAssgn
		}
		return star
	case '/':
		if p.rune() == '=' {
			p.rune()
			return quoAssgn
		}
		return slash
	case '^':
		switch p.rune() {
		case '^':
			if p.rune() == '=' && p.lang.in(LangZsh) {
				p.rune()
				return xorBoolAssgn
			}
			return dblCaret
		case '=':
			p.rune()
			return xorAssgn
		}
		return caret
	case '[':
		p.rune()
		return leftBrack
	case ']':
		p.rune()
		return rightBrack
	case ',':
		p.rune()
		return comma
	case '?':
		p.rune()
		return quest
	case ':':
		p.rune()
		return colon
	case '#':
		p.rune()
		return hash
	case '.':
		p.rune()
		return period
	}
	panic("unreachable")
}

func (p *Parser) newLit(r rune) {
	p.litKeepCR = false
	switch {
	case r < utf8.RuneSelf:
		p.litBs = p.litBuf[:1]
		p.litBs[0] = byte(r)
	case r == runeEOF || r == escNewl:
		// sentinel runes not present in the input as-is
		p.litBs = p.litBuf[:0]
	default:
		w := utf8.RuneLen(r)
		p.litBs = append(p.litBuf[:0], p.bs[p.bsp-uint(w):p.bsp]...)
	}
}

func (p *Parser) newQuotedLit(r rune) {
	p.newLit(r)
	p.litKeepCR = true
	if r == '\n' && p.crlf {
		p.litBs = append(p.litBuf[:0], '\r', '\n')
	}
}

func (p *Parser) appendQuotedEscNewl() {
	p.litBs = append(p.litBs, '\\')
	p.litBs = append(p.litBs, '\n')
}

// quotedPos includes the first byte of a CRLF or backslash-newline in literal data.
func (p *Parser) quotedPos() Pos {
	pos := p.nextPos()
	if p.crlf {
		col := pos.Col()
		if col > 0 {
			col--
		}
		return NewPos(pos.Offset()-1, pos.Line(), col)
	}
	if p.r == escNewl {
		return NewPos(pos.Offset()-1, pos.Line(), pos.Col())
	}
	return pos
}

func (p *Parser) endLit() (s string) {
	if p.r == runeEOF || p.r == escNewl {
		s = string(p.litBs)
	} else {
		s = string(p.litBs[:len(p.litBs)-p.w])
	}
	p.litBs = nil
	return s
}

// zshSubWordPart reports whether r starts a quoted or expanded word part
// within a flagged subscript pattern.
func (p *Parser) zshSubWordPart(r rune) bool {
	switch r {
	case '`', '"', '$', '\'':
		return true
	case '<', '>', '=':
		return p.peek() == '('
	}
	return false
}

// zshSubDelimiter reports whether r closes a flagged subscript argument.
func (p *Parser) zshSubDelimiter(r rune) bool {
	return p.zshSubBrackets == 0 && p.zshSubParens == 0 && (r == ',' || r == ']')
}

func (p *Parser) advanceLitZshSubPattern(r rune) {
	p.pos = p.quotedPos()
	p.newQuotedLit(r)
loop:
	for r != runeEOF {
		switch r {
		case '\\':
			p.rune()
		case escNewl:
			p.appendQuotedEscNewl()
		case '[':
			p.zshSubBrackets++
		case '(':
			p.zshSubParens++
		case ')':
			if p.zshSubParens > 0 {
				p.zshSubParens--
			}
		case ']', ',':
			if p.zshSubDelimiter(r) {
				break loop
			}
			if r == ']' && p.zshSubBrackets > 0 {
				p.zshSubBrackets--
			}
		default:
			if p.zshSubWordPart(r) {
				break loop
			}
		}
		r = p.rune()
	}
	p.tok, p.val = _Lit, p.endLit()
}

func (p *Parser) isLitRedir() bool {
	lit := p.litBs[:len(p.litBs)-1]
	if lit[0] == '{' && lit[len(lit)-1] == '}' {
		name := lit[1 : len(lit)-1]
		// Bash also allows an array element such as {name[idx]}.
		if p.lang.in(langBashLike) && len(name) > 0 && name[len(name)-1] == ']' {
			if i := bytes.IndexByte(name, '['); i > 0 && i < len(name)-2 {
				name = name[:i]
			}
		}
		return p.validName(string(name))
	}
	return numberLiteral(lit)
}

func positionalRuneParam[T rune | byte](r T) bool {
	switch r {
	case '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return true
	}
	return false
}

func singleRuneParam[T rune | byte](r T) bool {
	switch r {
	case '@', '*', '#', '$', '?', '!', '-':
		return true
	}
	return positionalRuneParam(r)
}

func paramNameRune[T rune | byte](r T) bool {
	return asciiLetter(r) || asciiDigit(r) || r == '_'
}

// zshNameRune reports whether r is a non-ASCII rune which Zsh allows anywhere
// in a parameter name. Zsh asks the locale's iswalnum, unless its MULTIBYTE
// option is off or POSIX_IDENTIFIERS is on. We assume the default options and a
// UTF-8 locale, where iswalnum follows the Unicode Alphabetic property and
// also accepts non-ASCII decimal digits, even at the start of a name.
func zshNameRune(r rune) bool {
	return r >= utf8.RuneSelf && (unicode.IsLetter(r) ||
		unicode.In(r, unicode.Nd, unicode.Nl, unicode.Other_Alphabetic))
}

// nameRune is like [paramNameRune], with the non-ASCII names of Zsh.
func (p *Parser) nameRune(r rune) bool {
	return paramNameRune(r) || p.lang.in(LangZsh) && zshNameRune(r)
}

// validName is like [ValidName], with the non-ASCII names of Zsh.
func (p *Parser) validName(val string) bool {
	if !p.lang.in(LangZsh) {
		return ValidName(val)
	}
	for i, r := range val {
		if !p.nameRune(r) || i == 0 && asciiDigit(r) {
			return false
		}
	}
	return val != ""
}

// paramNameStartRune reports whether a parameter name can begin with r,
// be it a single-rune name like $@ or a regular name like $foo.
func paramNameStartRune[T rune | byte](r T) bool {
	return singleRuneParam(r) || paramNameRune(r)
}

func (p *Parser) advanceLitOther(r rune) {
	keepCR := p.keepQuotedCR()
	if keepCR {
		p.pos = p.quotedPos()
		p.newQuotedLit(r)
	} else {
		p.newLit(r)
	}
	tok := _LitWord
loop:
	for ; r != runeEOF; r = p.rune() {
		switch r {
		case '\\': // escaped byte follows
			p.rune()
		case '\'', '"', '`', '$':
			tok = _Lit
			break loop
		case '}':
			if p.quote&allParamExp != 0 {
				break loop
			}
		case '/':
			if p.quote != paramExpExp {
				break loop
			}
		case ':', '=', '%', '^', ',', '?', '!', '~', '*':
			if p.quote&allArithmExpr != 0 {
				break loop
			}
		case '.':
			if !p.lang.in(LangZsh) && p.quote&allArithmExpr != 0 {
				break loop
			}
		case '[', ']':
			if p.lang.in(langBashLike|LangMirBSDKorn|LangZsh) && p.quote&allArithmExpr != 0 {
				break loop
			}
			fallthrough
		case '+', '-', ' ', '\t', ';', '&', '>', '<', '|', '(', ')', '\n', '\r':
			if p.quote&allKeepSpaces == 0 {
				break loop
			}
		}
	}
	p.tok, p.val = tok, p.endLit()
}

// zshNumRange peeks at the bytes after '<' to check for a zsh numeric
// range glob pattern like <->, <5->, <-10>, or <5-10>.
func (p *Parser) zshNumRange() bool {
	// Peeking a handful of bytes here should be enough.
	// TODO: This should loop for slow readers, e.g. those providing one byte at
	// a time. Use a loop and test it with [testing/iotest.OneByteReader].
	if int(p.bsp) >= len(p.bs) {
		p.fill()
	}
	rest := p.bs[p.bsp:]
	for len(rest) > 0 && rest[0] >= '0' && rest[0] <= '9' {
		rest = rest[1:]
	}
	if len(rest) == 0 || rest[0] != '-' {
		return false
	}
	rest = rest[1:]
	for len(rest) > 0 && rest[0] >= '0' && rest[0] <= '9' {
		rest = rest[1:]
	}
	return len(rest) > 0 && rest[0] == '>'
}

func (p *Parser) advanceLitNone(r rune) {
	p.eqlOffs = -1
	tok := _LitWord
loop:
	for p.newLit(r); r != runeEOF; r = p.rune() {
		switch r {
		case ' ', '\t', '\n', '&', '|', ';', ')':
			break loop
		case '(':
			break loop
		case '\\': // escaped byte follows
			if p.rune() == '\\' && p.peek() == '\r' {
				// A pair of backslashes leaves the following CR literal.
				p.rune()
			}
		case '>', '<':
			if r == '<' && p.lang.in(LangZsh) && p.zshNumRange() {
				// Zsh numeric range glob like <-> or <1-100>; consume until '>'.
				for {
					if r = p.rune(); r == '>' || r == runeEOF {
						break
					}
				}
				continue
			}
			if p.peek() == '(' {
				tok = _Lit
			} else if p.isLitRedir() {
				tok = _LitRedir
			}
			break loop
		case '`':
			if p.quote != subCmdBckquo {
				tok = _Lit
			}
			break loop
		case '"', '\'', '$':
			tok = _Lit
			break loop
		case '?', '*', '+', '@', '!':
			if p.extendedGlob() {
				tok = _Lit
				break loop
			}
		case '=':
			if p.eqlOffs < 0 {
				p.eqlOffs = len(p.litBs) - 1
			}
		case '}':
			if p.quote == subCmdBraces && len(p.litBs) == 1 {
				// A word-initial `}` closes the substitution even if
				// more characters follow, as in `${ foo;}bar`.
				p.rune()
				break loop
			}
		case '[':
			if p.litBs[0] == '{' && p.lang.in(langBashLike) {
				// In bash, words beginning with '{' are always kept whole,
				// so that {name[idx]} literals can prefix a redirect
				// operator below.
				break
			}
			if p.lang.in(langBashLike|LangMirBSDKorn|LangZsh) && len(p.litBs) > 1 && p.litBs[0] != '[' {
				tok = _Lit
				break loop
			}
		}
	}
	if p.crlf && p.scanningHeredocWord() {
		// A CR immediately after an unquoted fragment belongs to the word.
		p.litBs[len(p.litBs)-1] = '\r'
		p.litBs = append(p.litBs, '\n')
		p.crlf = false
	}
	p.tok, p.val = tok, p.endLit()
}

func (p *Parser) advanceLitDquote(r rune) {
	p.pos = p.quotedPos()
	tok := _LitWord
loop:
	for p.newQuotedLit(r); r != runeEOF; r = p.rune() {
		switch r {
		case '"':
			break loop
		case '\\': // escaped byte follows
			p.rune()
		case '`', '$':
			if p.forbidNested {
				// Heredoc delimiters undergo quote removal only.
				continue
			}
			fallthrough
		case escNewl:
			tok = _Lit
			break loop
		}
	}
	p.tok, p.val = tok, p.endLit()
}

func (p *Parser) advanceLitHdoc(r rune) {
	// A literal can start mid-line after an expansion or an escaped newline.
	// Only compare complete lines, starting before any tabs stripped by <<-.
	stripTabs := p.quote == hdocBodyTabs
	matchLine := p.lineStart
	joinIndented := stripTabs && p.lang.in(langBashLike|LangMirBSDKorn)
	start := p.nextPos()
	for r == escNewl {
		r = p.rune()
	}
	if start.Line() != p.nextPos().Line() && stripTabs && p.lang == LangZsh && r == '\t' {
		// Zsh keeps tabs after the continuation as data. Retain the
		// continuation before these tabs so formatting cannot turn this
		// physical line into a closer.
		p.pos, p.tok, p.val = start, _Lit, ""
		return
	}
	p.pos = p.nextPos()

	p.tok = _Lit
	p.newLit(r)
	var lStart, bodyEnd, checked int
	atLineStart := true
	joinCloser := !p.parsingDoc && p.lang != LangPOSIX
	var lPos Pos
	stop := p.hdocStops[len(p.hdocStops)-1]
	for ; ; r = p.rune() {
		if atLineStart {
			lineStart := len(p.litBs)
			if r != escNewl && r != runeEOF {
				lineStart -= p.w
			}
			joined := false
			for stripTabs && (r == '\t' || r == escNewl && joinIndented && matchLine) {
				joined = joined || r == escNewl
				r = p.rune()
			}
			lStart = len(p.litBs)
			if r != escNewl && r != runeEOF {
				lStart -= p.w
			}
			bodyEnd = lStart
			if joined {
				// If this is the closer, its indentation starts before
				// the first continuation and is outside the body.
				bodyEnd = lineStart
			}
			lPos = p.nextPos()
			atLineStart = false
			checked = 0
		}
		switch r {
		case escNewl:
			if joinCloser && matchLine && (!stripTabs || len(p.litBs) > lStart) {
				// Compare only the new segment. A delimiter can contain
				// arbitrarily many continuations, each read just once.
				prefix := p.litBs[lStart:]
				if len(prefix) <= len(stop) && bytes.Equal(prefix[checked:], stop[checked:len(prefix)]) {
					checked = len(prefix)
					continue
				}
			}
			fallthrough
		case '$':
			p.val = p.endLit()
			return
		case '\\': // escaped byte follows
			p.rune()
		case '`':
			if !p.backquoteEnd() {
				p.val = p.endLit()
				return
			}
			fallthrough
		case '\n', runeEOF:
			if p.parsingDoc {
				if r == runeEOF {
					p.tok = _LitWord
					p.val = p.endLit()
					return
				}
			} else if lStart >= 0 && (matchLine || stop == nil) {
				// Compare the current line with the stop word.
				line := p.litBs[lStart:]
				if r != runeEOF && len(line) > 0 {
					line = line[:len(line)-1] // minus trailing character
				}
				if bytes.Equal(line, stop) {
					p.tok = _LitWord
					p.val = p.endLit()[:bodyEnd]
					if p.val == "" {
						p.tok = _Newl
					}
					if stop != nil {
						p.hdocClosePos, p.hdocCloseEnd = lPos, p.nextPos()
					}
					p.hdocStops[len(p.hdocStops)-1] = nil
					return
				}
			}
			if r != '\n' {
				return // hit an unexpected EOF or closing backquote
			}
			atLineStart = true
			matchLine = true
		}
	}
}

func (p *Parser) quotedHdocWord(legacy []byte, allowEOF bool) (body *Word, allowUnclosed bool) {
	r := p.r
	p.newQuotedLit(r)
	pos := p.quotedPos()
	stop := p.hdocStops[len(p.hdocStops)-1]
	stopWithoutCR, stopHasCR := bytes.CutSuffix(stop, []byte{'\r'})
	allowUnclosed = allowEOF
	for ; r != runeEOF; r = p.rune() {
		for p.quote == hdocBodyTabs && r == '\t' {
			r = p.rune()
		}
		lStart := len(p.litBs)
		if r != escNewl && r != runeEOF {
			lStart -= p.w
			if r == '\n' && p.crlf {
				lStart--
			}
		}
		lPos := p.quotedPos()
	runeLoop:
		for {
			switch r {
			case runeEOF, '\n':
				break runeLoop
			case '`':
				if p.backquoteEnd() {
					break runeLoop
				}
			case escNewl:
				p.appendQuotedEscNewl()
				break runeLoop
			}
			r = p.rune()
		}
		if lStart < 0 {
			continue
		}
		// Compare the current line with the stop word.
		line := p.litBs[lStart:]
		if r != runeEOF && len(line) > 0 {
			line = line[:len(line)-1] // minus \n
		}
		if bytes.Equal(line, stop) {
			p.hdocClosePos, p.hdocCloseEnd = lPos, p.nextPos()
			p.hdocStops[len(p.hdocStops)-1] = nil
			val := p.endLit()[:lStart]
			if r == escNewl {
				// The backslash belongs to the closing word. Leave
				// only the newline for the next heredoc or token.
				p.r, p.w = '\n', 1
				p.col++
				p.hdocCloseEnd = p.nextPos()
			}
			if val == "" {
				return nil, false
			}
			return p.wordOne(p.lit(pos, val)), false
		}
		if !allowUnclosed && p.lang != LangMirBSDKorn {
			// A line that would close after stripping a CR from either
			// the opener or the body remains data until the real closer.
			lineWithoutCR, lineHasCR := bytes.CutSuffix(line, []byte{'\r'})
			allowUnclosed = lineHasCR && bytes.Equal(lineWithoutCR, stop) ||
				stopHasCR && bytes.Equal(line, stopWithoutCR) ||
				legacy != nil && bytes.Equal(line, legacy)
		}
		if allowUnclosed && r == '`' {
			break
		}
	}
	if p.lang == LangMirBSDKorn {
		// An empty delimiter can match mksh's implicit empty line at EOF.
		// A truncated body line (or opener) leaves no such line.
		allowUnclosed = len(stop) == 0 && r == runeEOF &&
			(p.lineStart || bytes.HasSuffix(p.litBs, []byte{'\n'}))
	}
	if !allowUnclosed {
		p.litBs = nil
		return nil, false
	}
	if val := p.endLit(); val != "" {
		return p.wordOne(p.lit(pos, val)), true
	}
	return nil, true
}

func (p *Parser) advanceLitRe(r rune) {
	for p.newLit(r); ; r = p.rune() {
		switch r {
		case '\\':
			p.rune()
		case '(':
			p.rxOpenParens++
		case ')':
			if p.rxOpenParens--; p.rxOpenParens < 0 {
				p.tok, p.val = _LitWord, p.endLit()
				p.quote = testExpr
				return
			}
		case ' ', '\t', '\n', ';', '&', '>', '<':
			if p.rxOpenParens <= 0 {
				p.tok, p.val = _LitWord, p.endLit()
				p.quote = testExpr
				return
			}
		case '"', '\'', '$', '`':
			p.tok, p.val = _Lit, p.endLit()
			return
		case runeEOF:
			p.tok, p.val = _LitWord, p.endLit()
			p.quote = noState
			return
		}
	}
}

func testUnaryOp(val string) UnTestOperator {
	switch val {
	case "!":
		return TsNot
	case "-e", "-a":
		return TsExists
	case "-f":
		return TsRegFile
	case "-d":
		return TsDirect
	case "-c":
		return TsCharSp
	case "-b":
		return TsBlckSp
	case "-p":
		return TsNmPipe
	case "-S":
		return TsSocket
	case "-L", "-h":
		return TsSmbLink
	case "-k":
		return TsSticky
	case "-g":
		return TsGIDSet
	case "-u":
		return TsUIDSet
	case "-G":
		return TsGrpOwn
	case "-O":
		return TsUsrOwn
	case "-N":
		return TsModif
	case "-r":
		return TsRead
	case "-w":
		return TsWrite
	case "-x":
		return TsExec
	case "-s":
		return TsNoEmpty
	case "-t":
		return TsFdTerm
	case "-z":
		return TsEmpStr
	case "-n":
		return TsNempStr
	case "-o":
		return TsOptSet
	case "-v":
		return TsVarSet
	case "-R":
		return TsRefVar
	default:
		return 0
	}
}

func testBinaryOp(val string) BinTestOperator {
	switch val {
	case "=":
		return TsMatchShort
	case "==":
		return TsMatch
	case "!=":
		return TsNoMatch
	case "=~":
		return TsReMatch
	case "-nt":
		return TsNewer
	case "-ot":
		return TsOlder
	case "-ef":
		return TsDevIno
	case "-eq":
		return TsEql
	case "-ne":
		return TsNeq
	case "-le":
		return TsLeq
	case "-ge":
		return TsGeq
	case "-lt":
		return TsLss
	case "-gt":
		return TsGtr
	default:
		return 0
	}
}
