package syntax

import "io"

// parenLookahead shares input between the parser and its delimiter probe.
// Bytes are retained only while an ambiguous expansion is being parsed or
// while the parser is replaying bytes already read by the probe.
type parenLookahead struct {
	base int64
	data []byte
	err  error

	active int
	plans  map[parenKey]parenPlan
	parts  map[parenPartKey]parenPart
}

type parenKey struct {
	offset            int64
	backquotes, dblBq int
	quoted, zshParam  bool
	zshSubscript      bool
	zshGroupQuoted    bool
	heredoc           bool
}

type parenPartKey struct {
	parenKey
	mkshArithm bool
}

type parenPlan struct {
	command bool
	invalid bool
	right   Pos
	drop    int64 // raw prefix lost when Zsh replays a continued candidate

	// For nested arithmetic, the delimiter probe can skip the entire
	// expansion without re-running its arithmetic or command grammar.
	endAfterParen parenCursor
}

type parenCursor struct {
	offs, line, col int64
	bsp, size       uint16
	r               rune
	w               uint8
	crlf, lineStart bool
	lastBquoteEsc   int
	readErr         error
	readEOF         bool
	readCRs         uint64
	unquotedCR      bool
}

type parenPart struct {
	node                WordPart
	err                 error
	end                 parenCursor
	tok                 token
	pos                 Pos
	peak                int
	readCRs, keptCRs    uint64
	unicodeHeredoc      Node
	unquotedCR, splitCR bool
}

func (p *Parser) parenOffset() int64 {
	return p.offs + int64(p.bsp) - int64(p.w)
}

func (p *Parser) parenCursor() parenCursor {
	return parenCursor{
		offs: p.offs, line: p.line, col: p.col, bsp: uint16(p.bsp), size: uint16(len(p.bs)),
		r: p.r, w: uint8(p.w), crlf: p.crlf, lineStart: p.lineStart, lastBquoteEsc: p.lastBquoteEsc,
		readErr: p.readErr, readEOF: p.readEOF, readCRs: p.readCRs, unquotedCR: p.unquotedEscapedCR,
	}
}

func (c parenCursor) restore(p *Parser) {
	p.offs, p.line, p.col, p.bsp = c.offs, c.line, c.col, uint(c.bsp)
	p.r, p.w, p.crlf, p.lineStart, p.lastBquoteEsc = c.r, int(c.w), c.crlf, c.lineStart, c.lastBquoteEsc
	p.readErr, p.readEOF = c.readErr, c.readEOF
	p.readCRs, p.unquotedEscapedCR = c.readCRs, c.unquotedCR
	start := c.offs - p.parens.base
	p.bs = p.parens.data[start : start+int64(c.size)]
}

func (p *Parser) fillParenLookahead() int {
	input := p.parens
	start := p.offs + int64(p.bsp) - input.base
	left := len(p.bs) - int(p.bsp)
	end := int(start) + left
	if end == len(input.data) && input.active == 0 {
		p.readErr = input.err
		p.releaseParenLookahead()
		return p.fill()
	}

	n := min(len(input.data)-end, bufSize-left)
	if n == 0 && input.err == nil {
		for n == 0 && input.err == nil {
			n, input.err = p.src.Read(p.readBuf[:bufSize-left])
		}
		input.data = append(input.data, p.readBuf[:n]...)
	}
	p.offs += int64(p.bsp)
	p.bsp = 0
	p.bs = input.data[start:int64(end+n)]
	if end+n == len(input.data) {
		p.readErr = input.err
		p.readEOF = input.err == io.EOF
		if n == 0 && !p.readEOF {
			p.err = p.readErr
		}
	}
	return n
}

func (p *Parser) releaseParenLookahead() {
	input := p.parens
	p.parens = nil
	if len(input.plans) > 4096 {
		input.plans = nil
	} else {
		clear(input.plans)
	}
	input.parts, input.err = nil, nil
	if cap(input.data) > 1<<20 {
		input.data = nil
	}
}

func (p *Parser) parenKey() parenKey {
	return parenKey{
		offset: p.parenOffset(), backquotes: p.openBquotes, dblBq: p.openBquoteDbls,
		quoted: p.quote == dblQuotes || p.paramExpKeepCR, zshParam: p.zshParam,
		zshSubscript:   p.zshSubscript,
		zshGroupQuoted: p.zshGroupQuoted,
		heredoc:        p.quote&(hdocBody|hdocBodyTabs) != 0,
	}
}

func (p *Parser) ambiguousParen() WordPart {
	if p.parens == nil {
		if p.parenStorage == nil {
			p.parenStorage = &parenLookahead{plans: make(map[parenKey]parenPlan)}
		}
		p.parens = p.parenStorage
		p.parens.base, p.parens.err = p.offs, p.readErr
		p.parens.data = append(p.parens.data[:0], p.bs...)
		p.bs = p.parens.data
	}
	input := p.parens
	if input.plans == nil {
		input.plans = make(map[parenKey]parenPlan)
	}
	input.active++
	defer func() {
		input.active--
		if input.active == 0 && p.offs+int64(len(p.bs)) == input.base+int64(len(input.data)) {
			p.readErr = input.err
			p.readEOF = input.err == io.EOF
			p.releaseParenLookahead()
		}
	}()

	plan := p.resolveParen()
	return p.parseParenPlan(plan)
}

func (p *Parser) parseParenPlan(plan parenPlan) WordPart {
	if plan.command && p.mkshArithm && p.err == nil {
		// mksh cannot retrace a command fallback while it is already
		// retracing an enclosing arithmetic expansion.
		p.curErr("command fallback inside an mksh arithmetic expansion")
		return &CmdSubst{Left: p.pos}
	}
	key := parenPartKey{p.parenKey(), p.mkshArithm}
	if part, ok := p.parens.parts[key]; ok && p.err == nil && len(p.accComs) == 0 {
		if part.err != nil && p.recoverErrorsMax == 0 {
			p.errPass(part.err)
			return part.node
		}
		if part.err == nil {
			return p.reuseParenPart(part)
		}
	}
	if _, depth := p.err.(ParseDepthError); depth {
		return &ArithmExp{Left: p.pos}
	}
	return p.parseUncachedParenPlan(key, plan)
}

func (p *Parser) reuseParenPart(part parenPart) WordPart {
	maxDepth := p.parseDepthLimit
	if maxDepth == 0 {
		maxDepth = maxNesting
	}
	if p.openNodes+part.peak > maxDepth {
		open := p.openNodes
		p.openNodes = maxDepth
		p.enterNode()
		p.openNodes = open
		return part.node
	}
	p.parenDepth = max(p.parenDepth, p.openNodes+part.peak)
	readCRs, escapedCR := p.readCRs, p.unquotedEscapedCR
	part.end.restore(p)
	p.readCRs = readCRs + part.readCRs
	p.unquotedEscapedCR = escapedCR || part.unquotedCR
	p.keptCRs += part.keptCRs
	if p.unicodeHeredoc == nil {
		p.unicodeHeredoc = part.unicodeHeredoc
	}
	p.crSplitHeredoc = part.splitCR
	p.tok, p.pos = part.tok, part.pos
	p.next()
	return part.node
}

func (p *Parser) parseUncachedParenPlan(key parenPartKey, plan parenPlan) WordPart {
	oldPeak := p.parenDepth
	p.parenDepth = p.openNodes
	readCRs, keptCRs := p.readCRs, p.keptCRs
	canSave := p.parenScout && len(p.accComs) == 0
	var node WordPart
	var recovered bool
	if plan.command && !plan.invalid && p.err == nil {
		p.tok = dollParen
		if plan.drop > 0 {
			end := p.parenOffset() + plan.drop
			for p.r != runeEOF && p.parenOffset() < end {
				p.rune()
			}
		}
		cs := p.cmdSubstBody()
		if plan.right.IsValid() && p.err == nil && cs.Right != plan.right {
			p.posErr(cs.Left, "ambiguous %q has a different closing parenthesis in %s", "$(", p.lang)
		}
		node, recovered = cs, cs.Right.IsRecovered()
	} else {
		ar := p.arithmExpansionBody()
		if plan.invalid && p.err == nil {
			p.matchingErr(ar.Left, dollDblParen, dblRightParen)
		}
		if plan.right.IsValid() && p.err == nil && ar.Right != plan.right {
			p.posErr(ar.Left, "ambiguous %q has a different closing parenthesis in %s", "$((", p.lang)
		}
		node, recovered = ar, ar.Right.IsRecovered()
	}
	if canSave && len(p.accComs) == 0 && p.err == nil && !recovered {
		p.saveParenPart(key, parenPart{
			node: node, end: p.parenCursor(), tok: p.tok, pos: p.pos, peak: p.parenDepth - p.openNodes,
			readCRs: p.readCRs - readCRs, keptCRs: p.keptCRs - keptCRs,
			unicodeHeredoc: p.unicodeHeredoc, unquotedCR: p.unquotedEscapedCR, splitCR: p.crSplitHeredoc,
		})
	} else if canSave {
		switch p.err.(type) {
		case ParseError, LangError:
			p.saveParenPart(key, parenPart{node: node, err: p.err})
		}
	}
	p.parenDepth = max(p.parenDepth, oldPeak)
	if !recovered {
		p.next()
	}
	return node
}

func (p *Parser) saveParenPart(key parenPartKey, part parenPart) {
	if p.parens.parts == nil {
		p.parens.parts = make(map[parenPartKey]parenPart)
	}
	p.parens.parts[key] = part
}

func (p *Parser) resolveParen() parenPlan {
	key := p.parenKey()
	if cached, ok := p.parens.plans[key]; ok {
		return cached
	}

	// Isolate token lookahead, comment queues, heredocs, allocation batches,
	// and recovery from the original parse. Nested arithmetic candidates
	// scanned by this probe share the delimiter cache.
	probe := Parser{
		src: p.src, parens: p.parens, f: p.f, lang: p.lang, quote: p.quote,
		keepComments: p.keepComments,
		openNodes:    p.openNodes, parseDepthLimit: p.parseDepthLimit,
		openBquotes: p.openBquotes, openBquoteDbls: p.openBquoteDbls,
		paramExpKeepCR: p.paramExpKeepCR, zshParam: p.zshParam,
		zshSubscript: p.zshSubscript, zshSubQuoted: p.zshSubQuoted,
		zshGroupQuoted: p.zshGroupQuoted,
		parenScout:     true,
		mkshArithm:     p.mkshArithm,
	}
	probe.curComs = &probe.accComs
	p.parenCursor().restore(&probe)
	probe.pos, probe.tok = p.pos, p.tok
	plan := probe.probeParen()
	if depth, ok := probe.err.(ParseDepthError); ok {
		p.errPass(depth)
	}
	return plan
}

// probeParen classifies the expansion without parsing an arithmetic AST.
// Bash first requires a balanced lexical pair, then consults comments during
// substitution. mksh stops at the inner close. Zsh uses its double-quote
// rules for a math candidate, including brackets and literal quote marks.
func (p *Parser) probeParen() parenPlan {
	key := p.parenKey()
	if cached, ok := p.parens.plans[key]; ok {
		return cached
	}

	start := p.parenCursor()
	left, oldQuote := p.pos, p.quote
	p.quote = parenProbe
	// Each nested ambiguous candidate keeps several delimiter-probe frames
	// live. Charge those frames as nesting work so the parser reaches its
	// configured limit before a shallow-stack runtime such as js/wasm does.
	oldNodes := p.openNodes
	for range 3 {
		p.enterNode()
		if p.err != nil {
			break
		}
	}
	defer func() { p.openNodes = oldNodes }()

	var raw parenScan
	if p.err == nil {
		raw = p.scanParen(false, key.heredoc)
	}
	selected := raw
	if p.err == nil && raw.right.IsValid() && raw.comment && p.lang.in(langBashLike) {
		start.restore(p)
		selected = p.scanParen(true, key.heredoc)
		if !selected.plan.command && selected.outer.IsValid() && raw.right != selected.right {
			// Bash checks the arithmetic candidate's parenthesis balance
			// again without skipping comments. A closer hidden by a
			// comment can turn a candidate with adjacent closers into a
			// command substitution.
			selected.plan = parenPlan{command: true, right: selected.outer}
		}
		if !key.quoted && raw.outer != selected.outer {
			selected.plan.invalid = true
		}
	}
	p.quote, p.pos, p.tok = oldQuote, left, dollDblParen
	start.restore(p)

	plan := selected.plan
	if p.err != nil {
		// Ordinary syntax errors still come from the parser of the chosen
		// grammar. A probe refusal must survive either alternative.
		if _, depth := p.err.(ParseDepthError); !depth {
			p.err = nil
			plan = parenPlan{}
		}
	}
	p.parens.plans[key] = plan
	return plan
}

type parenScan struct {
	plan    parenPlan
	right   Pos
	outer   Pos
	comment bool
}

func (p *Parser) scanParen(comments, heredoc bool) (result parenScan) {
	oldTick := p.probeZshTick
	p.probeZshTick = false
	defer func() { p.probeZshTick = oldTick }()
	p.rune() // '(' after '$('
	p.next()
	depth, brackets := 0, 0
	var dropped int64
	blank := false
	for p.tok != _EOF {
		if p.tok != illegalTok {
			if p.tok == dollDblParen {
				plan := p.probeParen()
				if p.err != nil {
					return result
				}
				if !plan.command && plan.right.IsValid() && !plan.invalid && p.err == nil {
					plan.endAfterParen.restore(p)
					p.next()
					blank = false
					continue
				}
				p.parseParenPlan(plan)
			} else if p.wordPart() == nil {
				// An enclosing backquote can end the word without
				// consuming the token. Leave the syntax error to the
				// regular parser.
				break
			}
			blank = false
			continue
		}

		r, pos := p.probeRune, p.pos
		switch r {
		case '`':
			p.probeZshTick = !p.probeZshTick
		case '#':
			if p.lang.in(langBashLike) && blank {
				result.comment = true
				if comments {
					for p.r != '\n' && p.r != runeEOF {
						p.rune()
					}
				}
			}
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
				break
			}
			if p.lang == LangZsh && (brackets > 0 || p.probeZshTick) {
				result.plan.command, result.plan.drop = true, dropped
				return result
			}
			if !result.right.IsValid() {
				result.right = pos
				if p.lang != LangZsh || heredoc || p.zshGroupQuoted {
					p.skipEscNewl()
				}
				if p.r == ')' {
					result.outer = p.nextPos()
					p.rune()
					result.plan.right, result.plan.endAfterParen = pos, p.parenCursor()
					return result
				}
				result.plan.command, result.plan.drop = true, dropped
				if !p.lang.in(langBashLike) {
					return result
				}
			} else {
				result.outer, result.plan.right = pos, pos
				return result
			}
		case '[':
			brackets++
		case ']':
			brackets--
			if p.lang == LangZsh && brackets < 0 {
				result.plan.command, result.plan.drop = true, dropped
				return result
			}
		case escNewl:
			if p.lang == LangZsh && !heredoc && !result.right.IsValid() {
				dropped += 2
			}
		}
		if r != escNewl {
			blank = r == ' ' || r == '\t' || r == '\n'
		}
		p.next()
	}
	// Bash's initial word lexer still requires the outer close even if the
	// inner delimiter alone looked like the start of a fallback.
	result.plan = parenPlan{}
	return result
}

// nextParenProbe uses the normal dollar and quote lexers to make nested
// word parts opaque. Everything else is data until a parenthesis delimiter
// is found, including shell operators such as << and case-pattern tokens.
func (p *Parser) nextParenProbe() {
	r := p.r
	p.probeRune, p.pos, p.tok, p.spaced = r, p.nextPos(), illegalTok, false
	switch r {
	case '$':
		if p.probeZshTick {
			p.rune()
			return
		}
		p.tok = p.dollarToken(p.lang == LangZsh)
		if p.lang.in(langBashLike) && p.tok == dollBrace &&
			p.r != '|' && p.r != ' ' && p.r != '\t' && p.r != '\n' {
			// Bash's initial delimiter pass treats ordinary parameter
			// expansion text as part of the surrounding math candidate.
			p.tok = illegalTok
		}
		return
	case '`':
		if p.lang != LangZsh {
			p.tok = bckQuote
			return
		}
	case '\'', '"':
		if p.lang != LangZsh {
			p.tok = p.regToken(r)
			return
		}
	case '\\':
		p.rune()
		if p.lang != LangZsh || p.r == ')' || p.r == '$' || p.r == '\\' || p.r == '`' {
			p.rune()
		}
		return
	}
	p.rune()
}
