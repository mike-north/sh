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
	key := splitParenKey{offset, p.openBquotes, p.openBquoteDbls, p.zshParamQuoted}
	outerPeak := p.splitPeak
	p.splitPeak = p.openNodes
	defer func() { p.splitPeak = max(p.splitPeak, outerPeak) }()

	if saved, ok := p.splitInput.parens[key]; ok && p.canReuseSplitParen() &&
		p.openNodes+saved.depth <= p.nestingLimit() {
		p.splitPeak += saved.depth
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
	p.splitPeak = max(p.splitPeak, probe.splitPeak)
	if probe.splitPeak > p.nestingLimit() {
		// A depth refusal ends parsing, even if a different grammar
		// might have needed less nesting.
		p.errPass(probe.err)
		return ar
	}
	if probe.err == nil && probe.tok == rightParen && probe.r == ')' {
		end := probe.splitLexerEnd()
		end.restore(p)
		p.saveSplitParen(key, ar, end)
		return p.endSplitParen(ar)
	}

	canSave := p.canReuseSplitParen()
	cs := p.cmdSubstBody()
	if p.err != nil || p.tok != rightParen {
		p.endSplitParen(cs)
		if canSave && p.err != nil {
			p.saveSplitParen(key, cs, splitLexer{})
		}
		return cs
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
	probe.splitInput, probe.splitPeak = p.splitInput, p.openNodes
	probe.openBquotes, probe.openBquoteDbls = p.openBquotes, p.openBquoteDbls
	probe.zshParamQuoted = p.zshParamQuoted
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
	zshParamQuoted      bool
}

type splitParenResult struct {
	part  WordPart
	err   error
	end   splitLexer
	depth int // additional nesting used to choose and parse this expansion
}

func (p *Parser) canReuseSplitParen() bool {
	return p.recoverErrorsMax == 0 && len(p.accComs) == 0
}

func (p *Parser) saveSplitParen(key splitParenKey, part WordPart, end splitLexer) {
	if p.splitPeak <= p.nestingLimit() {
		p.splitInput.parens[key] = splitParenResult{part, p.err, end, p.splitPeak - p.openNodes}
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
