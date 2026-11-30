// Copyright (c) 2026, Daniel Martí <mvdan@mvdan.cc>
// See LICENSE for licensing information

package syntax

import "io"

// splitParen parses a dollar and two parentheses separated by a continuation.
// Try the ordinary arithmetic grammar first, then replay the input as a
// command substitution if arithmetic fails. Only the split spelling needs
// this choice.
func (p *Parser) splitParen() WordPart {
	if p.splitInput == nil {
		p.beginSplitInput()
		defer p.endSplitInput()
	}
	// A nested expansion can be visited by both alternatives of its parent.
	// Save the completed subtree and lexer position so it is parsed once.
	// The rune is the second opening parenthesis. Use its raw offset so
	// large inputs cannot alias when the exported Pos runs out of bits.
	offset := p.offs + int64(p.bsp) - int64(p.w)
	key := splitParenKey{offset, p.openBquotes, p.openBquoteDbls, p.inDoubleQuotes()}
	outerPeak, outerDecisionPeak := p.splitPeak, p.splitDecisionPeak
	p.splitPeak, p.splitDecisionPeak = p.openNodes, p.openNodes
	defer func() {
		p.splitPeak = max(p.splitPeak, outerPeak)
		p.splitDecisionPeak = max(p.splitDecisionPeak, outerDecisionPeak)
	}()

	saved, found := p.splitInput.parens[key]
	// If both alternatives failed at a shallower depth, the command
	// alternative cannot make this expansion valid at a deeper depth.
	commandFailed := found && saved.err != nil && p.openNodes >= saved.startDepth && p.canReuseSplitParen()
	limit := p.nestingLimit()
	// A depth refusal on the arithmetic path also holds at any deeper
	// nesting if the command alternative has already failed.
	arithmeticRefused := saved.startDepth+saved.depth > limit
	if found && p.canReuseSplitParen() && (p.openNodes == saved.startDepth ||
		p.openNodes+saved.decisionDepth <= limit ||
		commandFailed && (arithmeticRefused || p.openNodes+saved.depth <= limit)) {
		p.splitPeak += saved.depth
		p.splitDecisionPeak += saved.decisionDepth
		if saved.err != nil {
			p.errPass(saved.err)
			return saved.part
		}
		saved.end.restore(p)
		return p.endSplitParen(saved.part)
	}

	probe := p.splitArithmParser()
	ar := &ArithmExp{Left: p.pos}
	probe.next()
	if probe.got(hash) {
		probe.checkLang(ar.Left, LangMirBSDKorn, "unsigned expressions")
		ar.Unsigned = true
	}
	ar.X = probe.followArithm(dollDblParen, ar.Left)
	p.splitDecisionPeak = max(p.splitDecisionPeak, probe.splitPeak, probe.splitDecisionPeak)
	if probe.err == nil && probe.tok == rightParen && probe.r == ')' {
		p.splitPeak = probe.splitPeak
		end := probe.splitLexerEnd()
		end.restore(p)
		p.saveSplitParen(key, ar, end)
		return p.endSplitParen(ar)
	}
	if probe.err == nil {
		probe.arithmMatchingErr(ar.Left, dollDblParen, dblRightParen)
		if probe.err == nil {
			probe.matchingErr(ar.Left, dollDblParen, dblRightParen)
		}
	}
	// Dash keeps the arithmetic interpretation even without a pair of
	// closing parentheses.
	if p.lang.in(LangPOSIX) || commandFailed {
		p.splitPeak = probe.splitPeak
		p.errPass(probe.err)
		if !commandFailed {
			p.saveSplitParen(key, ar, splitLexer{})
		}
		return ar
	}

	canSave := p.canReuseSplitParen()
	command := splitParenCommand{
		open:   p.nextPos(),
		quoted: p.inDoubleQuotes(),
	}
	oldCommand := p.splitCommand
	p.splitCommand = &command
	cs := p.cmdSubstBody()
	p.splitCommand = oldCommand
	if p.err != nil || p.tok != rightParen || !command.sawSubshell || command.arithmetic {
		// A failed command attempt leaves the compact arithmetic error.
		p.splitDecisionPeak = max(p.splitDecisionPeak, p.splitPeak)
		p.splitPeak = probe.splitPeak
		p.err = nil
		p.errPass(probe.err)
		if canSave {
			p.saveSplitParen(key, ar, splitLexer{})
		}
		return ar
	}
	if canSave && len(p.accComs) == 0 {
		p.saveSplitParen(key, cs, p.splitLexerEnd())
	}
	return p.endSplitParen(cs)
}

func (p *Parser) splitArithmParser() *Parser {
	probe := NewParser(Variant(p.lang), KeepComments(p.keepComments))
	probe.reset()
	probe.f = p.f
	probe.stopAt = p.stopAt
	probe.openNodes, probe.parseDepthLimit = p.openNodes, p.parseDepthLimit
	probe.splitInput = p.splitInput
	probe.splitPeak, probe.splitDecisionPeak = p.openNodes, p.openNodes
	probe.openBquotes, probe.openBquoteDbls = p.openBquotes, p.openBquoteDbls
	probe.paramQuoted = p.paramQuoted
	probe.quote = p.quote
	p.splitLexerEnd().restore(probe)
	probe.rune() // consume the second opening parenthesis
	probe.quote, probe.tok = arithmExpr, dollDblParen
	return probe
}

func (p *Parser) endSplitParen(part WordPart) WordPart {
	switch x := part.(type) {
	case *ArithmExp:
		old := p.preNested(arithmExpr)
		x.Right = p.arithmEnd(dollDblParen, x.Left, old)
	case *CmdSubst:
		x.Right = p.matched(x.Left, dollParen, rightParen)
	}
	return part
}

type splitParenKey struct {
	offset              int64
	backquotes, dblBack int
	paramQuoted         bool
}

type splitParenResult struct {
	part          WordPart
	err           error
	end           splitLexer
	startDepth    int
	depth         int // additional nesting on the selected path
	decisionDepth int // additional nesting across attempted alternatives
}

func (p *Parser) canReuseSplitParen() bool {
	return p.recoverErrorsMax == 0 && len(p.accComs) == 0
}

func (p *Parser) saveSplitParen(key splitParenKey, part WordPart, end splitLexer) {
	p.splitInput.parens[key] = splitParenResult{
		part: part, err: p.err, end: end,
		startDepth:    p.openNodes,
		depth:         p.splitPeak - p.openNodes,
		decisionDepth: max(p.splitPeak, p.splitDecisionPeak) - p.openNodes,
	}
}

// splitParenCommand observes the initial subshell in the command
// alternative. A closing pair belonging to the arithmetic interpretation
// makes the arithmetic error decisive, even if that same text makes a
// syntactically valid command substitution.
type splitParenCommand struct {
	open                    Pos
	quoted                  bool
	sawSubshell, inSubshell bool
	arithmetic              bool
	zshTextDepth            int
}

func (p *Parser) observeSplitCommandQuote(text string) {
	if c := p.splitCommand; c != nil && c.inSubshell && p.lang.in(LangZsh) {
		c.observeText(p.lang, []byte(text))
	}
}

func (c *splitParenCommand) observeText(lang LangVariant, text []byte) {
	zsh := lang.in(LangZsh)
	var quote byte
	depth := 0
	if zsh {
		depth = c.zshTextDepth
	}
	for i := 0; i < len(text); i++ {
		b := text[i]
		if b == '\\' && quote != '\'' {
			i++
			continue
		}
		if quote != 0 {
			if b == quote {
				quote = 0
			}
			continue
		}
		switch b {
		case '\'', '"', '`':
			// Zsh counts parentheses inside quoted text.
			if !zsh {
				quote = b
			}
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			} else if lang.in(langBashLike) && !c.quoted ||
				c.inSubshell && !lang.in(langBashLike) && i+1 < len(text) && text[i+1] == ')' {
				c.arithmetic = true
			}
		}
	}
	if zsh {
		c.zshTextDepth = depth
	}
	// The initial arithmetic-delimiter scan still looks for balanced
	// quotes before it can retry using command syntax and skip the comment.
	if quote != 0 && (c.inSubshell || lang.in(langBashLike)) {
		c.arithmetic = true
	}
}

// splitLexer records input and token positions without borrowing either
// parser's mutable read buffer.
type splitLexer struct {
	reader          splitParenReader
	offs, line, col int64
	bsp, size       uint
	r               rune
	w               int
	pos             Pos
	tok             token
	readErr         error
	readEOF, spaced bool
	lastBquoteEsc   int
}

func (p *Parser) splitLexerEnd() splitLexer {
	return splitLexer{
		reader: *p.src.(*splitParenReader),
		offs:   p.offs, line: p.line, col: p.col,
		bsp: p.bsp, size: uint(len(p.bs)), r: p.r, w: p.w,
		pos: p.pos, tok: p.tok, readErr: p.readErr, readEOF: p.readEOF,
		lastBquoteEsc: p.lastBquoteEsc, spaced: p.spaced,
	}
}

func (s splitLexer) restore(p *Parser) {
	if r, ok := p.src.(*splitParenReader); ok {
		*r = s.reader
	} else {
		reader := s.reader
		p.src = &reader
	}
	p.offs, p.line, p.col = s.offs, s.line, s.col
	p.bsp, p.r, p.w = s.bsp, s.r, s.w
	p.pos, p.tok, p.readErr, p.readEOF = s.pos, s.tok, s.readErr, s.readEOF
	p.lastBquoteEsc, p.spaced = s.lastBquoteEsc, s.spaced
	p.bs = p.readBuf[:s.size]
	if s.size > 0 {
		start := s.offs - s.reader.input.base
		copy(p.bs, s.reader.input.data[start:start+int64(s.size)])
	}
}

// splitParenInput records bytes read by either alternative. Readers share the
// bytes, with independent cursors and the original read boundaries so that
// lookahead on short reads behaves like the regular lexer.
type splitParenInput struct {
	base   int64
	data   []byte
	ends   []int
	err    error
	parens map[splitParenKey]splitParenResult
}

type splitParenReader struct {
	input     *splitParenInput
	src       io.Reader
	at, chunk int
}

func (p *Parser) beginSplitInput() {
	r, ok := p.src.(*splitParenReader)
	if !ok || r.input == nil {
		src := p.src
		if ok {
			src = r.src
		}
		input := &splitParenInput{
			base: p.offs, data: append([]byte(nil), p.bs...), err: p.readErr,
		}
		r = &splitParenReader{input: input, src: src, at: len(input.data)}
		p.src = r
	}
	p.splitInput = r.input
	p.splitInput.parens = make(map[splitParenKey]splitParenResult)
}

func (p *Parser) endSplitInput() {
	r := p.src.(*splitParenReader)
	r.input.parens = nil
	if r.at == len(r.input.data) {
		p.src = r.src
		if p.readErr == nil {
			p.readErr = r.input.err
		}
	}
	p.splitInput = nil
}

func (r *splitParenReader) Read(dst []byte) (int, error) {
	input := r.input
	switch {
	case input == nil:
		return r.src.Read(dst)
	case r.at < len(input.data):
		end := input.ends[r.chunk]
		n := copy(dst, input.data[r.at:end])
		r.at += n
		if r.at == end {
			r.chunk++
		}
		if r.at == len(input.data) {
			return n, input.err
		}
		return n, nil
	case input.parens == nil:
		r.input = nil // replay completed; resume unbuffered parsing
		if input.err != nil {
			return 0, input.err
		}
		return r.src.Read(dst)
	case input.err != nil:
		return 0, input.err
	default:
		n, err := r.src.Read(dst)
		input.err = err
		if n > 0 {
			input.data = append(input.data, dst[:n]...)
			input.ends = append(input.ends, len(input.data))
			r.at += n
			r.chunk++
		}
		return n, err
	}
}
