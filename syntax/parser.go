// Copyright (c) 2016, Daniel Martí <mvdan@mvdan.cc>
// See LICENSE for licensing information

package syntax

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"iter"
	"math/bits"
	"slices"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/internal"
)

// ParserOption is a function which can be passed to NewParser
// to alter its behavior. To apply option to existing Parser
// call it directly, for example KeepComments(true)(parser).
type ParserOption func(*Parser)

// KeepComments makes the parser parse comments and attach them to
// nodes, as opposed to discarding them.
func KeepComments(enabled bool) ParserOption {
	return func(p *Parser) { p.keepComments = enabled }
}

// LangVariant describes a shell language variant to use when tokenizing and
// parsing shell code. The zero value is [LangBash].
//
// This type implements [flag.Value] so that it can be used as a CLI flag.
type LangVariant int

// TODO(v4): the zero value should be left as an unset and invalid value.
// TODO(v4): the type should be uint32 now that we use this as a bitset;
// an unsigned integer is clearer, and being agnostic to uint size avoids issues.

const (
	// LangBash corresponds to the GNU Bash language, as described in its
	// manual at https://www.gnu.org/software/bash/manual/bash.html.
	//
	// We currently follow Bash version 5.2.
	//
	// Its string representation is "bash".
	LangBash LangVariant = 1 << iota

	// LangPOSIX corresponds to the POSIX Shell language, as described at
	// https://pubs.opengroup.org/onlinepubs/9699919799/utilities/V3_chap02.html.
	//
	// Its string representation is "posix" or "sh".
	LangPOSIX

	// LangMirBSDKorn corresponds to the MirBSD Korn Shell, also known as
	// mksh, as described at http://www.mirbsd.org/htman/i386/man1/mksh.htm.
	// Note that it shares some features with Bash, due to the shared
	// ancestry that is ksh.
	//
	// We currently follow mksh version 59.
	//
	// Its string representation is "mksh".
	LangMirBSDKorn

	// LangBats corresponds to the Bash Automated Testing System language,
	// as described at https://github.com/bats-core/bats-core. Note that
	// it's just a small extension of the Bash language.
	//
	// Its string representation is "bats".
	LangBats

	// LangZsh corresponds to the Z shell, as described at https://www.zsh.org/.
	//
	// Note that its support in the syntax package is experimental and
	// incomplete for now. See https://github.com/mvdan/sh/issues/120.
	//
	// We currently follow Zsh version 5.9.
	//
	// Its string representation is "zsh".
	LangZsh

	// langResolvedVariantsCount is the number of variants declared above,
	// that is, langResolvedVariants.count() as a constant.
	langResolvedVariantsCount = iota

	// LangAuto corresponds to automatic language detection,
	// commonly used by end-user applications like shfmt,
	// which can guess a file's language variant given its filename or shebang.
	//
	// At this time, [Variant] does not support LangAuto.
	LangAuto LangVariant = 1 << langResolvedVariantsCount

	// langBashLegacy is what [LangBash] used to be, when it was zero.
	// We still support it for the sake of backwards compatibility.
	langBashLegacy LangVariant = 0

	// langResolvedVariants contains all known variants except [LangAuto],
	// which is meant to resolve to another variant.
	langResolvedVariants = LangBash | LangPOSIX | LangMirBSDKorn | LangBats | LangZsh

	// langBashLike contains Bash plus all variants which are extensions of it.
	langBashLike = LangBash | LangBats
)

// Variant changes the shell language variant that the parser will
// accept.
//
// The passed language variant must be one of the constant values defined in
// this package.
func Variant(l LangVariant) ParserOption {
	l = l.parserVariant()
	return func(p *Parser) { p.lang = l }
}

func (l LangVariant) parserVariant() LangVariant {
	switch l {
	case langBashLegacy:
		l = LangBash
	case LangBash, LangPOSIX, LangMirBSDKorn, LangBats, LangZsh:
	case LangAuto:
		panic("LangAuto is not supported by the parser at this time")
	default:
		panic(fmt.Sprintf("unknown shell language variant: %#b", l))
	}
	return l
}

func (l LangVariant) String() string {
	switch l {
	case langBashLegacy, LangBash:
		return "bash"
	case LangPOSIX:
		return "posix"
	case LangMirBSDKorn:
		return "mksh"
	case LangBats:
		return "bats"
	case LangZsh:
		return "zsh"
	case LangAuto:
		return "auto"
	}
	return "unknown shell language variant"
}

func (l *LangVariant) Set(s string) error {
	switch s {
	case "bash":
		*l = LangBash
	case "posix", "sh", "dash":
		*l = LangPOSIX
	case "mksh":
		*l = LangMirBSDKorn
	case "bats":
		*l = LangBats
	case "zsh":
		*l = LangZsh
	case "auto":
		*l = LangAuto
	default:
		return fmt.Errorf("unknown shell language variant: %q", s)
	}
	return nil
}

func (l LangVariant) in(l2 LangVariant) bool {
	return l&l2 == l
}

func (l LangVariant) count() int {
	return bits.OnesCount32(uint32(l))
}

func (l LangVariant) index() int {
	return bits.TrailingZeros32(uint32(l))
}

func (l LangVariant) bits() iter.Seq[LangVariant] {
	return func(yield func(LangVariant) bool) {
		for n := LangVariant(1); n < langResolvedVariants; n <<= 1 {
			if l&n == 0 {
				continue
			}
			if !yield(n) {
				return
			}
		}
	}
}

// StopAt configures the lexer to stop at an arbitrary word, treating it
// as if it were the end of the input. It can contain any characters
// except whitespace, and cannot be over four bytes in size.
//
// This can be useful to embed shell code within another language, as
// one can use a special word to mark the delimiters between the two.
//
// As a word, it will only apply when following whitespace or a
// separating token. For example, StopAt("$$") will act on the inputs
// "foo $$" and "foo;$$", but not on "foo '$$'".
//
// The match is done by prefix, so the example above will also act on
// "foo $$bar".
func StopAt(word string) ParserOption {
	if len(word) > 4 {
		panic("stop word can't be over four bytes in size")
	}
	if strings.ContainsAny(word, " \t\n\r") {
		panic("stop word can't contain whitespace characters")
	}
	return func(p *Parser) { p.stopAt = []byte(word) }
}

// RecoverErrors allows the parser to skip up to a maximum number of
// errors in the given input on a best-effort basis.
// This can be useful to tab-complete an interactive shell prompt,
// or when providing diagnostics on slightly incomplete shell source.
//
// Currently, this only helps with mandatory tokens from the shell grammar
// which are not present in the input. They result in position fields
// or nodes whose position report [Pos.IsRecovered] as true.
//
// For example, given the input
//
//	(foo |
//
// the result will contain two recovered positions; first, the pipe requires
// a statement to follow, and as [Stmt.Pos] reports, the entire node is recovered.
// Second, the subshell needs to be closed, so [Subshell.Rparen] is recovered.
func RecoverErrors(maximum int) ParserOption {
	return func(p *Parser) { p.recoverErrorsMax = maximum }
}

// NewParser allocates a new [Parser] and applies any number of options.
func NewParser(options ...ParserOption) *Parser {
	p := &Parser{
		lang: LangBash,
	}
	for _, opt := range options {
		opt(p)
	}
	return p
}

// Parse reads and parses a shell program with an optional name. It
// returns the parsed program if no issues were encountered. Otherwise,
// an error is returned. Reads from r are buffered.
//
// Parse can be called more than once, but not concurrently. That is, a
// Parser can be reused once it is done working.
// A binding limit selected with ParseNestingLimit returns ParseDepthError without
// a partial File; the parser remains reusable through its ordinary reset path.
func (p *Parser) Parse(r io.Reader, name string) (*File, error) {
	p.reset()
	p.f = &File{Name: name}
	p.src = r
	p.rune()
	p.next()
	p.f.Stmts, p.f.Last = p.stmtList()
	if p.err == nil {
		// EOF immediately after heredoc word so no newline to
		// trigger the parsing error.
		p.doHeredocs()
	}
	p.rejectDiscardedCR()
	if _, ok := p.err.(ParseDepthError); ok {
		return nil, p.err
	}
	return p.f, p.err
}

// Stmts is a pre-iterators API which now wraps [Parser.StmtsSeq].
//
// Deprecated: use [Parser.StmtsSeq].
func (p *Parser) Stmts(r io.Reader, fn func(*Stmt) bool) error {
	for stmt, err := range p.StmtsSeq(r) {
		if err != nil {
			return err
		}
		if !fn(stmt) {
			break
		}
	}
	return nil
}

// StmtsSeq reads and parses statements one at a time via an iterator.
func (p *Parser) StmtsSeq(r io.Reader) iter.Seq2[*Stmt, error] {
	p.reset()
	p.f = &File{}
	p.src = r
	return func(yield func(*Stmt, error) bool) {
		p.rune()
		p.next()
		p.stmts(yield)
		if p.err == nil {
			// EOF immediately after heredoc word so no newline to
			// trigger the parsing error.
			p.doHeredocs()
		}
		p.rejectDiscardedCR()
		if p.err != nil {
			// Yield any final error from the parser.
			yield(nil, p.err)
		}
	}
}

type wrappedReader struct {
	p  *Parser
	rd io.Reader

	lastLine    int64
	accumulated []*Stmt
	yield       func([]*Stmt, error) bool
}

func (w *wrappedReader) Read(p []byte) (n int, err error) {
	// If we lexed a newline for the first time, we just finished a line, so
	// we may need to give a callback for the edge cases below not covered
	// by [Parser.Stmts].
	if (w.p.r == '\n' || w.p.r == escNewl) && w.p.line > w.lastLine {
		if w.p.Incomplete() {
			// Incomplete statement; call back to print "> ".
			if !w.yield(w.accumulated, w.p.err) {
				return 0, io.EOF
			}
		} else if len(w.accumulated) == 0 {
			// Nothing was parsed; call back to print another "$ ".
			if !w.yield(nil, w.p.err) {
				return 0, io.EOF
			}
		}
		w.lastLine = w.p.line
	}
	return w.rd.Read(p)
}

// Interactive is a pre-iterators API which now wraps [Parser.InteractiveSeq].
//
// Deprecated: use [Parser.InteractiveSeq].
func (p *Parser) Interactive(r io.Reader, fn func([]*Stmt) bool) error {
	for stmts, err := range p.InteractiveSeq(r) {
		if err != nil {
			return err
		}
		if !fn(stmts) {
			break
		}
	}
	return nil
}

// InteractiveSeq implements what is necessary to parse statements in an
// interactive shell. The parser will call the given function under two
// circumstances outlined below.
//
// If a line containing any number of statements is parsed, the function will be
// called with said statements.
//
// If a line ending in an incomplete statement is parsed, the function will be
// called with any fully parsed statements, and [Parser.Incomplete] will return true.
//
// One can imagine a simple interactive shell implementation as follows:
//
//	fmt.Fprintf(os.Stdout, "$ ")
//	parser.Interactive(os.Stdin, func(stmts []*syntax.Stmt) bool {
//		if parser.Incomplete() {
//			fmt.Fprintf(os.Stdout, "> ")
//			return true
//		}
//		run(stmts)
//		fmt.Fprintf(os.Stdout, "$ ")
//		return true
//	}
//
// If the callback function returns false, parsing is stopped and the function
// is not called again.
func (p *Parser) InteractiveSeq(r io.Reader) iter.Seq2[[]*Stmt, error] {
	return func(yield func([]*Stmt, error) bool) {
		w := wrappedReader{p: p, rd: r, yield: yield}
		for stmts, err := range p.StmtsSeq(&w) {
			w.accumulated = append(w.accumulated, stmts)
			if err != nil {
				if !yield(w.accumulated, err) {
					break
				}
				// If the caller wishes, they can continue in the presence of parse errors.
				// TODO: does this even work? Write tests for it. This only came up
				continue
			}
			// We finished parsing a statement and we're at a newline token,
			// so we finished fully parsing a number of statements. Call
			// back to run the statements and print "$ ".
			if p.tok == _Newl {
				if !yield(w.accumulated, nil) {
					break
				}
				w.accumulated = w.accumulated[:0]
				// The callback above would already print "$ ", so we
				// don't want the subsequent wrappedReader.Read to cause
				// another "$ " print thinking that nothing was parsed.
				w.lastLine = w.p.line + 1
			}
		}
	}
}

// Words is a pre-iterators API which now wraps [Parser.WordsSeq].
//
// Deprecated: use [Parser.WordsSeq].
func (p *Parser) Words(r io.Reader, fn func(*Word) bool) error {
	for w, err := range p.WordsSeq(r) {
		if err != nil {
			return err
		}
		if !fn(w) {
			break
		}
	}
	return nil
}

// WordsSeq reads and parses a sequence of words alongside any error encountered.
//
// Newlines are skipped, meaning that multi-line input will work fine. If the
// parser encounters a token that isn't a word, such as a semicolon, an error
// will be returned.
//
// Note that the lexer doesn't currently tokenize spaces, so it may need to read
// a non-space byte such as a newline or a letter before finishing the parsing
// of a word. This will be fixed in the future.
func (p *Parser) WordsSeq(r io.Reader) iter.Seq2[*Word, error] {
	p.reset()
	p.f = &File{}
	p.src = r
	return func(yield func(*Word, error) bool) {
		p.rune()
		p.next()
		for {
			p.got(_Newl)
			w := p.getWord()
			if w == nil {
				if p.tok != _EOF {
					p.curErr("%#q is not a valid word", p.tok)
				}
				if p.err != nil {
					yield(nil, p.err)
				}
				return
			}
			if !yield(w, nil) {
				return
			}
		}
	}
}

// Document parses a single here-document word. That is, it parses the input as
// if they were lines following a <<EOF redirection.
//
// In practice, this is the same as parsing the input as if it were within
// double quotes, but without having to escape all double quote characters.
// Similarly, the here-document word parsed here cannot be ended by any
// delimiter other than reaching the end of the input.
func (p *Parser) Document(r io.Reader) (*Word, error) {
	p.reset()
	p.f = &File{}
	p.src = r
	p.rune()
	p.quote = hdocBody
	p.hdocStops = [][]byte{[]byte("MVDAN_CC_SH_SYNTAX_EOF")}
	p.parsingDoc = true
	p.next()
	w := p.getWord()
	return w, p.err
}

// Arithmetic parses a single arithmetic expression. That is, as if the input
// were within the $(( and )) tokens.
func (p *Parser) Arithmetic(r io.Reader) (ArithmExpr, error) {
	p.reset()
	p.f = &File{}
	p.src = r
	p.rune()
	p.quote = arithmExpr
	p.next()
	expr := p.arithmExpr(false)
	return expr, p.err
}

// Parser holds the internal state of the parsing mechanism of a
// program.
type Parser struct {
	src       io.Reader
	bs        []byte // current chunk of read bytes
	bsp       uint   // offset within [Parser.bs] for the rune after [Parser.r]
	r         rune   // next rune; [runeEOF] when it went past EOF, or we stopped
	w         int    // width of [Parser.r]
	crlf      bool   // the current newline was read from CRLF
	lineStart bool   // the current rune follows a logical newline

	f *File

	spaced bool // whether [Parser.tok] has whitespace on its left

	err     error // lexer/parser error
	readErr error // got a read error, but bytes left
	readEOF bool  // [Parser.src] already gave us an [io.EOF] error

	tok token  // current token
	val string // current value (valid if tok is _Lit*)

	// position of [Parser.r], to be converted to [Parser.pos] later
	offs, line, col int64

	pos Pos // position of tok
	// A Zsh function header may read one token past a literal prefix to
	// distinguish a trailing dollar from a word part in the body.
	zshFuncLookahead struct {
		pos Pos
		tok token
		r   rune
	}

	quote          quoteState // current lexer state
	paramExpKeepCR bool       // words in a double-quoted parameter expansion contain literal CRLF
	eqlOffs        int        // position of '=' in [Parser.val] when [Parser.tok].isLit is true

	keepComments bool
	lang         LangVariant

	stopAt []byte

	recoveredErrors  int
	recoverErrorsMax int

	forbidNested bool
	zshParam     bool
	// A continued Zsh dollar can leave the opening parentheses to the word
	// lexer. Its command uses that outer word's lexical restrictions.
	zshGroupStart  Pos
	zshGroup       bool
	zshGroupQuoted bool // continuations were removed from a parenthesized word's double quotes
	parens         *parenLookahead
	parenStorage   *parenLookahead
	probeRune      rune
	probeZshTick   bool
	parenScout     bool
	parenDepth     int
	mkshArithm     bool

	// list of pending heredoc bodies
	buriedHdocs int
	heredocs    []*Redirect

	hdocStops [][]byte // stack of end words for open heredocs

	hdocClosePos, hdocCloseEnd Pos // bounds of the last closing heredoc word

	parsingDoc bool // true if using [Parser.Document]

	// openNodes tracks how many entire statements, words, or expressions
	// we're currently parsing.
	// A non-zero number means that we require certain tokens or words before
	// reaching EOF, used for [Parser.Incomplete].
	// It is also the nesting work limited by the upstream or binding policy.
	// It counts parser recursion, not the height of the syntax tree: the
	// elements of a flat list, pipeline, or left-associative arithmetic chain
	// are siblings, each counted from the depth of the chain itself.
	openNodes int
	// parseDepthLimit selects binding policy without changing per-input state.
	// Zero retains maxNesting; reset clears openNodes but preserves this option.
	parseDepthLimit int
	// openBquotes is how many levels of backquotes are open at the moment.
	openBquotes int
	// openBquoteDbls is how many of those backquote levels began inside
	// double quotes, where backslashes also escape double quotes.
	openBquoteDbls int

	// lastBquoteEsc is how many times the last backquote token was escaped
	lastBquoteEsc int

	rxOpenParens   int
	rxFirstPart    bool
	zshSubBrackets int
	zshSubParens   int
	zshSubQuoted   bool
	zshSubscript   bool

	accComs []Comment
	curComs *[]Comment

	// Count carriage returns in the input and those retained in literal
	// nodes, comments, or matched heredoc closers.
	readCRs, keptCRs  uint64
	unquotedEscapedCR bool
	unicodeHeredoc    Node
	// A bare CR can split a heredoc word in the lexer. Track its
	// continuation up to a shell word boundary for Unicode detection.
	crSplitHeredoc bool

	litBatch  []Lit
	wordBatch []wordAlloc

	readBuf   [bufSize]byte
	litBuf    [bufSize]byte
	litBs     []byte
	litKeepCR bool // preserve carriage returns in the current literal
}

// Incomplete reports whether the parser needs more input bytes
// to finish properly parsing a statement or word.
//
// It is only safe to call while the parser is blocked on a read. For an example
// use case, see [Parser.Interactive].
func (p *Parser) Incomplete() bool {
	// If there are any open nodes, we need to finish them.
	// If we're constructing a literal, we need to finish it.
	return p.openNodes > 0 || len(p.litBs) > 0
}

const bufSize = 1 << 10

// maxNesting is how deeply statements, words, and expressions may be nested,
// so that a small input cannot overflow the Go stack when recursively parsing
// or walking the syntax tree. Bash fails at a few thousand nested subshells.
//
// Operator chains such as "a && b && c", "a | b | c" and "1 + 2 + 3" are not
// nesting. They are parsed by loops into left-deep [BinaryCmd] or
// [BinaryArithm] trees, which the printer, [Walk], and [BinaryArithm.Pos]
// also follow with loops, so their length is not limited here.
const maxNesting = 10_000

// enterNode increments [Parser.openNodes], enforcing the selected nesting limit.
// It must be paired with a call to [Parser.leaveNode],
// or with restoring [Parser.openNodes] to its previous value.
func (p *Parser) enterNode() {
	p.openNodes++
	if p.parenScout {
		p.parenDepth = max(p.parenDepth, p.openNodes)
	}
	limit := maxNesting
	if p.parseDepthLimit > 0 {
		limit = p.parseDepthLimit
	}
	if p.openNodes > limit {
		if p.parseDepthLimit > 0 {
			// Use the existing terminal EOF path so recovery options cannot turn a
			// resource refusal into resumed parsing or a successful partial tree.
			p.errPass(ParseDepthError{MaxDepth: limit, Depth: p.openNodes})
		} else {
			p.curErr("nesting is deeper than %d levels", limit)
		}
	}
}

func (p *Parser) leaveNode() { p.openNodes-- }

func (p *Parser) reset() {
	p.tok, p.val = illegalTok, ""
	p.zshFuncLookahead.tok = illegalTok
	p.eqlOffs = 0
	p.bs, p.bsp = nil, 0
	p.offs, p.line, p.col = 0, 1, 1
	p.r, p.w, p.crlf = 0, 0, false
	p.readCRs, p.keptCRs = 0, 0
	p.unquotedEscapedCR, p.crSplitHeredoc = false, false
	p.unicodeHeredoc = nil
	p.err, p.readErr, p.readEOF = nil, nil, false
	p.quote, p.forbidNested = noState, false
	p.paramExpKeepCR = false
	p.zshParam = false
	p.zshGroupStart, p.zshGroup, p.zshGroupQuoted = Pos{}, false, false
	if p.parens != nil {
		p.releaseParenLookahead()
	}
	p.parenScout, p.parenDepth = false, 0
	p.mkshArithm = false
	p.zshSubQuoted = false
	p.zshSubscript = false
	p.openNodes = 0
	p.recoveredErrors = 0
	p.heredocs, p.buriedHdocs = p.heredocs[:0], 0
	p.hdocStops = nil
	p.hdocClosePos, p.hdocCloseEnd = Pos{}, Pos{}
	p.parsingDoc = false
	p.openBquotes = 0
	p.openBquoteDbls = 0
	p.accComs = nil
	p.accComs, p.curComs = nil, &p.accComs
	p.litBatch = nil
	p.wordBatch = nil
	p.litBs, p.litKeepCR = nil, false
}

// nextPos returns the position of the next rune, [Parser.r].
func (p *Parser) nextPos() Pos {
	if p.zshFuncLookahead.tok != illegalTok {
		return p.zshFuncLookahead.pos
	}
	// Basic protection against offset overflow;
	// note that an offset of 0 is valid, so we leave the maximum.
	offset := min(p.offs+int64(p.bsp)-int64(p.w), offsetMax)
	var line, col uint
	if p.line <= lineMax {
		line = uint(p.line)
	}
	if p.col <= colMax {
		col = uint(p.col)
	}
	return NewPos(uint(offset), line, col)
}

func (p *Parser) lit(pos Pos, val string) *Lit {
	if len(p.litBatch) == 0 {
		p.litBatch = make([]Lit, 32)
	}
	l := &p.litBatch[0]
	p.litBatch = p.litBatch[1:]
	l.ValuePos = pos
	l.ValueEnd = p.nextPos()
	if p.forbidNested && p.quote == dblQuotes && p.r == escNewl {
		// escNewl's column marks the backslash, but its offset is on the LF.
		end := l.ValueEnd
		l.ValueEnd = NewPos(end.Offset()-1, end.Line(), end.Col())
	}
	l.Value = val
	p.keepCRs(val)
	return l
}

func (p *Parser) keepCRs(s string) {
	if p.readCRs != 0 {
		p.keptCRs += uint64(strings.Count(s, "\r"))
	}
}

func (p *Parser) discardedCR() bool {
	return p.readCRs > p.keptCRs || p.unquotedEscapedCR
}

func (p *Parser) rejectDiscardedCR() {
	if p.err == nil && p.unicodeHeredoc != nil && p.discardedCR() {
		p.posErr(p.unicodeHeredoc.Pos(), "unsupported carriage return in input with a Unicode heredoc delimiter "+
			"(bare outside quotes or heredoc bodies, or preceded by a backslash outside a CR-preserving literal)")
	}
}

type wordAlloc struct {
	word  Word
	parts [1]WordPart
}

func (p *Parser) wordAnyNumber() *Word {
	if len(p.wordBatch) == 0 {
		p.wordBatch = make([]wordAlloc, 32)
	}
	alloc := &p.wordBatch[0]
	p.wordBatch = p.wordBatch[1:]
	w := &alloc.word
	w.Parts = p.wordParts(alloc.parts[:0])
	return w
}

func (p *Parser) wordOne(part WordPart) *Word {
	if len(p.wordBatch) == 0 {
		p.wordBatch = make([]wordAlloc, 32)
	}
	alloc := &p.wordBatch[0]
	p.wordBatch = p.wordBatch[1:]
	w := &alloc.word
	w.Parts = alloc.parts[:1]
	w.Parts[0] = part
	return w
}

func (p *Parser) call(w *Word) *CallExpr {
	var alloc struct {
		ce CallExpr
		ws [4]*Word
	}
	ce := &alloc.ce
	ce.Args = alloc.ws[:1]
	ce.Args[0] = w
	return ce
}

type quoteState uint32

const (
	// The initial state of the parser.
	noState quoteState = 1 << iota

	// Used when parsing parameter expansions; use with [Parser.rune],
	// [Parser.next] always returns [illegalTok].
	runeByRune

	// unquotedWordCont exists purely so that the '#' in $foo#bar does not
	// get parsed as a comment; it's a tiny variation on [noState].
	unquotedWordCont

	subCmd
	subCmdBckquo
	// subCmdBraces is like subCmd, but for `${ stmts;}` and `${|stmts;}`,
	// whose bodies end at a word beginning with `}`.
	subCmdBraces
	dblQuotes
	hdocWord
	hdocBody
	hdocBodyTabs
	arithmExpr
	arithmExprLet
	arithmExprCmd
	testExpr
	testExprRegexp
	switchCase
	// paramExpArithm is a subscript like ${a[i]}, which can be a string key
	// rather than an arithmetic expression when the array is associative.
	paramExpArithm
	// zshSubPattern is the pattern word after flags in a Zsh subscript.
	zshSubPattern
	parenProbe
	// paramExpSlice is a slice like ${a:i:j}, which is always arithmetic.
	paramExpSlice
	paramExpRepl
	paramExpExp
	arrayElems

	allKeepSpaces = runeByRune | paramExpRepl | dblQuotes | hdocBody |
		hdocBodyTabs | paramExpRepl | paramExpExp | zshSubPattern
	allRegTokens = noState | unquotedWordCont | subCmd | subCmdBckquo | subCmdBraces |
		hdocWord | switchCase | arrayElems | testExpr
	allArithmExpr = arithmExpr | arithmExprLet | arithmExprCmd |
		paramExpArithm | paramExpSlice
	allParamExp = paramExpArithm | paramExpSlice | paramExpRepl | paramExpExp
)

type saveState struct {
	quote          quoteState
	buriedHdocs    int
	zshGroup       bool
	zshGroupQuoted bool
}

func (p *Parser) preNested(quote quoteState) (s saveState) {
	s.quote, s.buriedHdocs = p.quote, p.buriedHdocs
	s.zshGroup, s.zshGroupQuoted = p.zshGroup, p.zshGroupQuoted
	switch quote {
	case subCmd, subCmdBckquo, subCmdBraces:
		p.zshGroupQuoted = false
		fallthrough
	case arithmExpr:
		p.zshGroup = false
	}
	p.buriedHdocs, p.quote = len(p.heredocs), quote
	return s
}

func (p *Parser) postNested(s saveState) {
	p.quote, p.buriedHdocs = s.quote, s.buriedHdocs
	p.zshGroup, p.zshGroupQuoted = s.zshGroup, s.zshGroupQuoted
}

func init() {
	internal.RedirectHeredocInfo = func(redirect any) *internal.HeredocInfo {
		return &redirect.(*Redirect).hdocInfo
	}
	internal.FuncDeclNameWords = func(decl any) any {
		return &decl.(*FuncDecl).nameWords
	}
}

var errBashHeredocQuoteMarker = errors.New("heredoc delimiter contains a Bash quoting byte")

type heredocWordFlags struct {
	nonASCIIUnicode bool
	quoteMarker     bool // a byte Bash prefixes with a marker during quote removal
	zsh             bool // use Zsh ANSI-C escapes
	legacy          bool // older parsers used a simpler quote removal
}

// parsePrintedHeredocDelimiter uses the redirect lexer to check that the
// printed opener contains exactly the expected operator and delimiter word.
func (p *Parser) parsePrintedHeredocDelimiter(prefix, text string, r *Redirect, autoDialect bool) ([]byte, bool, bool, error) {
	op := r.Op
	if !utf8.ValidString(text) || p.lang != LangZsh && strings.ContainsRune(text, '\x00') {
		return nil, false, false, errors.New("invalid bytes in printed heredoc delimiter")
	}
	p.reset()
	p.f = &File{}
	p.src = strings.NewReader(prefix + text + "\n")
	p.rune()
	p.next()
	if p.tok != token(op) {
		return nil, false, false, errors.New("invalid printed heredoc operator")
	}
	p.quote, p.forbidNested = hdocWord, true
	p.next()
	w := p.getWord()
	if p.err != nil {
		return nil, false, false, p.err
	}
	if w == nil {
		return nil, false, false, errors.New("printed heredoc delimiter must be a single word")
	}
	printed := &Redirect{Op: op, Word: w}
	stop, quoted, nonASCIIUnicode, err := decodeHeredocDelimiter(printed, p.lang)
	if err == errBashHeredocQuoteMarker && autoDialect && r.Word.Pos().IsValid() {
		// A parsed delimiter that matched with these bytes already present
		// could not have used the Bash rule. Keep rejecting new markers.
		if _, _, _, originalErr := decodeHeredocDelimiter(r, p.lang); originalErr == errBashHeredocQuoteMarker {
			stop, quoted, nonASCIIUnicode, err = decodeHeredocDelimiter(printed, LangPOSIX)
		}
	}
	if err != nil {
		return nil, false, false, err
	}
	if nonASCIIUnicode && p.discardedCR() {
		return nil, false, false, errors.New("carriage return in heredoc delimiter")
	}
	end := uint(len(prefix) + len(text))
	if w.Pos().Offset() != uint(len(prefix)) || w.End().Offset() != end ||
		p.tok != _Newl || p.nextPos().Offset() != end {
		return nil, false, false, errors.New("printed heredoc delimiter must be a single word")
	}
	return stop, quoted, nonASCIIUnicode, nil
}

func decodeHeredocDelimiter(r *Redirect, lang LangVariant) (buf []byte, quoted, nonASCIIUnicode bool, err error) {
	buf = make([]byte, 0, 4)
	flags := heredocWordFlags{zsh: lang == LangZsh}
	for _, wp := range r.Word.Parts {
		var partQuoted bool
		buf, partQuoted, err = unquotedWordPart(buf, wp, false, &flags)
		quoted = quoted || partQuoted
		if err != nil {
			return buf, quoted, flags.nonASCIIUnicode, err
		}
	}
	// Validate after joining the parts, since byte escapes in different parts
	// can form a single UTF-8 character.
	switch {
	case !utf8.Valid(buf):
		err = errors.New("heredoc delimiter contains invalid UTF-8")
	case bytes.ContainsRune(buf, '\n'):
		err = errors.New("heredoc delimiter contains a newline")
	case lang.in(langBashLike) && quoted && flags.quoteMarker:
		err = errBashHeredocQuoteMarker
	case r.Op == DashHdoc && len(buf) > 0 && buf[0] == '\t':
		// Bash tries an exact match before stripping tabs from the line.
		err = errors.New("heredoc delimiter starts with a tab after <<-")
	}
	return buf, quoted, flags.nonASCIIUnicode, err
}

func unquotedWordPart(buf []byte, wp WordPart, quotes bool, flags *heredocWordFlags) (_ []byte, quoted bool, err error) {
	switch wp := wp.(type) {
	case *Lit:
		escaped := false
		for i := 0; i < len(wp.Value); i++ {
			// Within double quotes, only some backslashes are escapes.
			if b := wp.Value[i]; b == '\\' && (!quotes || !flags.legacy &&
				i+1 < len(wp.Value) && dquoteEscaped(wp.Value[i+1])) {
				if i++; i < len(wp.Value) {
					buf = append(buf, wp.Value[i])
				}
				quoted = true
				escaped = false
			} else {
				// Bash marks unprotected control bytes in a quoted word,
				// including bytes outside the quoted fragments. Inside
				// double quotes a backslash protects these bytes even
				// though quote removal keeps the backslash.
				if !escaped && (b == '\x01' || b == '\x7f') {
					flags.quoteMarker = true
				}
				escaped = b == '\\'
				buf = append(buf, b)
			}
		}
	case *SglQuoted:
		start := len(buf)
		if wp.Dollar && !flags.legacy {
			buf, err = appendANSIQuoted(buf, wp.Value, &flags.nonASCIIUnicode, flags.zsh)
		} else {
			buf = append(buf, wp.Value...)
		}
		if err == nil {
			flags.quoteMarker = flags.quoteMarker || bytes.ContainsAny(buf[start:], "\x01\x7f")
		}
		quoted = true
	case *DblQuoted:
		for _, wp2 := range wp.Parts {
			buf, _, err = unquotedWordPart(buf, wp2, true, flags)
			if err != nil {
				break
			}
		}
		quoted = true
	default:
		return nil, false, errors.New("unsupported word part in heredoc delimiter")
	}
	return buf, quoted, err
}

// legacyHeredocDelimiter returns the spelling used before full quote removal.
func legacyHeredocDelimiter(w *Word) []byte {
	stop := make([]byte, 0, 4)
	flags := heredocWordFlags{legacy: true}
	for _, part := range w.Parts {
		stop, _, _ = unquotedWordPart(stop, part, false, &flags)
	}
	return stop
}

func (p *Parser) readHeredocDelimiter(r *Redirect) ([]byte, bool, bool, error) {
	stop, quoted, nonASCIIUnicode, err := decodeHeredocDelimiter(r, p.lang)
	if nonASCIIUnicode && err == nil && bareHeredocCR(r.Word) {
		err = errors.New("unsupported carriage return in input with a Unicode heredoc delimiter")
	}
	if nonASCIIUnicode && p.unicodeHeredoc == nil {
		p.unicodeHeredoc = r.Word
	}
	return stop, quoted, nonASCIIUnicode, err
}

func bareHeredocCR(w *Word) bool {
	for _, part := range w.Parts {
		if lit, ok := part.(*Lit); ok && strings.ContainsRune(lit.Value, '\r') {
			return true
		}
	}
	return false
}

func (p *Parser) doHeredocs() {
	hdocs := p.heredocs[p.buriedHdocs:]
	if len(hdocs) == 0 {
		// Nothing do do; don't even issue a read.
		return
	}
	old := p.quote
	p.heredocs = p.heredocs[:p.buriedHdocs]
	for i, r := range hdocs {
		if p.err != nil {
			break
		}
		p.quote = hdocBody
		if r.Op == DashHdoc {
			p.quote = hdocBodyTabs
		}
		stop, quoted, nonASCIIUnicode, err := p.readHeredocDelimiter(r)
		if err != nil {
			p.posErr(r.Word.Pos(), "%s", err)
			break
		}
		p.hdocStops = append(p.hdocStops, stop)
		if i == 0 || p.r == '\n' {
			p.rune()
		}
		var allowUnclosed bool
		if quoted {
			legacy := legacyHeredocDelimiter(r.Word)
			if p.lang == LangZsh {
				for _, part := range r.Word.Parts {
					if sq, ok := part.(*SglQuoted); ok && sq.Dollar {
						bashStop, _, _, _ := decodeHeredocDelimiter(r, LangBash)
						if !bytes.Equal(stop, bashStop) {
							r.hdocInfo |= internal.HeredocZsh
						}
						break
					}
				}
			}
			allowEOF := nonASCIIUnicode ||
				r.hdocInfo&internal.HeredocZsh != 0 && bytes.IndexByte(stop, 0) < 0
			if bytes.Equal(stop, legacy) || p.lang == LangMirBSDKorn {
				legacy = nil
			}
			r.Hdoc, allowUnclosed = p.quotedHdocWord(legacy, allowEOF)
		} else {
			p.next()
			r.Hdoc = p.getWord()
		}
		if p.hdocStops[len(p.hdocStops)-1] == nil {
			r.ClosePos, r.CloseEnd = p.hdocClosePos, p.hdocCloseEnd
			// The formatter regenerates these bytes from the delimiter.
			p.keptCRs += uint64(bytes.Count(stop, []byte{'\r'}))
		} else if allowUnclosed {
			r.hdocInfo |= internal.HeredocPartial
		} else {
			p.rejectDiscardedCR()
			if p.err == nil {
				p.posErr(r.Pos(), "unclosed here-document %#q", stop)
			}
		}
		p.hdocStops = p.hdocStops[:len(p.hdocStops)-1]
	}
	p.quote = old
}

func (p *Parser) got(tok token) bool {
	if p.tok == tok {
		p.next()
		return true
	}
	return false
}

func (p *Parser) gotRsrv(val string) (Pos, bool) {
	pos := p.pos
	if p.tok == _LitWord && p.val == val {
		p.next()
		return pos, true
	}
	return pos, false
}

func (p *Parser) recoverError() bool {
	if p.recoveredErrors < p.recoverErrorsMax {
		p.recoveredErrors++
		return true
	}
	return false
}

type noQuote string

func (s noQuote) Format(f fmt.State, verb rune) {
	f.Write([]byte(s))
}

func (t token) Format(f fmt.State, verb rune) {
	if t < _realTokenBoundary && verb == 'q' {
		// EOF, Lit and the others should not be quoted in error messages
		// as they are not real shell syntax like `if` or `{`.
		f.Write([]byte(t.String()))
	} else {
		fmt.Fprintf(f, fmt.FormatString(f, verb), t.String())
	}
}

func (p *Parser) followErr(pos Pos, left, right any) {
	p.posErr(pos, "%#q must be followed by %#q", left, right)
}

func (p *Parser) followErrExp(pos Pos, left any) {
	p.followErr(pos, left, noQuote("an expression"))
}

func (p *Parser) follow(lpos Pos, left string, tok token) {
	if !p.got(tok) {
		p.followErr(lpos, left, tok)
	}
}

func (p *Parser) followRsrv(lpos Pos, left, val string) Pos {
	pos, ok := p.gotRsrv(val)
	if !ok {
		if p.recoverError() {
			return recoveredPos
		}
		p.followErr(lpos, left, val)
	}
	return pos
}

func (p *Parser) followStmts(left string, lpos Pos, stops ...string) ([]*Stmt, []Comment) {
	// Language variants disallowing empty command lists:
	// * [LangPOSIX]: "A list is a sequence of one or more AND-OR lists...".
	// * [LangBash]: "A list is a sequence of one or more pipelines..."
	//
	// Language variants allowing empty command lists:
	// * [LangZsh]: "A list is a sequence of zero or more sublists...".
	// * [LangMirBSDKorn]: "Lists of commands can be created by separating pipelines...";
	//   note that the man page is not explicit, but the shell clearly allows e.g. `{ }`.
	if p.got(semicolon) {
		if p.lang.in(LangZsh | LangMirBSDKorn) {
			return nil, nil // allow an empty list
		}
		p.followErr(lpos, left, noQuote("a statement list"))
		return nil, nil
	}
	stmts, last := p.stmtList(stops...)
	if len(stmts) < 1 {
		if p.lang.in(LangZsh | LangMirBSDKorn) {
			return nil, nil // allow an empty list
		}
		if p.recoverError() {
			return []*Stmt{{Position: recoveredPos}}, nil
		}
		p.followErr(lpos, left, noQuote("a statement list"))
	}
	return stmts, last
}

func (p *Parser) followWordTok(tok token, pos Pos) *Word {
	w := p.getWord()
	if w == nil {
		if p.recoverError() {
			return p.wordOne(&Lit{ValuePos: recoveredPos})
		}
		p.followErr(pos, tok, noQuote("a word"))
	}
	return w
}

func (p *Parser) stmtEnd(n Node, start, end string) Pos {
	pos, ok := p.gotRsrv(end)
	if !ok {
		if p.recoverError() {
			return recoveredPos
		}
		p.posErr(n.Pos(), "%#q statement must end with %#q", start, end)
	}
	return pos
}

func (p *Parser) quoteErr(lpos Pos, quote token) {
	p.posErr(lpos, "reached %#q without closing quote %#q", p.tok, quote)
}

func (p *Parser) matchingErr(lpos Pos, left, right token) {
	p.posErr(lpos, "reached %#q without matching %#q with %#q", p.tok, left, right)
}

func (p *Parser) matched(lpos Pos, left, right token) Pos {
	pos := p.pos
	if !p.got(right) {
		if p.recoverError() {
			return recoveredPos
		}
		p.matchingErr(lpos, left, right)
	}
	return pos
}

func (p *Parser) errPass(err error) {
	if p.err == nil {
		p.err = err
		p.bsp = uint(len(p.bs)) + 1
		p.r = runeEOF
		p.w = 1
		p.tok = _EOF
	}
}

// IsIncomplete reports whether a Parser error could have been avoided with
// extra input bytes. For example, if an [io.EOF] was encountered while there was
// an unclosed quote or parenthesis.
func IsIncomplete(err error) bool {
	perr, ok := err.(ParseError)
	return ok && perr.Incomplete
}

// TODO: probably redo with a [LangVariant] argument.
// Perhaps offer an iterator version as well.

// IsKeyword returns true if the given word is a language keyword
// in POSIX Shell or Bash.
func IsKeyword(word string) bool {
	// This list has been copied from the bash 5.1 source code, file y.tab.c +4460
	// TODO: should we include entries for zsh here? e.g. "{}", "repeat", "always", ...
	switch word {
	case
		"!",
		"[[", // only if COND_COMMAND is defined
		"]]", // only if COND_COMMAND is defined
		"case",
		"coproc", // only if COPROCESS_SUPPORT is defined
		"do",
		"done",
		"else",
		"esac",
		"fi",
		"for",
		"function",
		"if",
		"in",
		"select", // only if SELECT_COMMAND is defined
		"then",
		"time", // only if COMMAND_TIMING is defined
		"until",
		"while",
		"{",
		"}":
		return true
	}
	return false
}

// ParseError represents an error found when parsing a source file, from which
// the parser cannot recover.
type ParseError struct {
	Filename string
	Pos      Pos
	Text     string

	Incomplete bool
}

func (e ParseError) Error() string {
	if e.Filename == "" {
		return fmt.Sprintf("%s: %s", e.Pos, e.Text)
	}
	return fmt.Sprintf("%s:%s: %s", e.Filename, e.Pos, e.Text)
}

// LangError is returned when the parser encounters code that is only valid in
// other shell language variants. The error includes what feature is not present
// in the current language variant, and what languages support it.
type LangError struct {
	Filename string
	Pos      Pos

	// TODO(v4): replace the Langs slice with a single LangVariant bitset,
	// which is what the parser uses internally already.

	// Feature briefly describes which language feature caused the error.
	Feature string
	// Langs lists some of the language variants which support the feature.
	Langs []LangVariant
	// LangUsed is the language variant used which led to the error.
	LangUsed LangVariant
}

func (e LangError) Error() string {
	var sb strings.Builder
	if e.Filename != "" {
		sb.WriteString(e.Filename)
		sb.WriteString(":")
	}
	sb.WriteString(e.Pos.String())
	sb.WriteString(": ")
	sb.WriteString(e.Feature)
	if strings.HasSuffix(e.Feature, "s") {
		sb.WriteString(" are a ")
	} else {
		sb.WriteString(" is a ")
	}
	for i, lang := range e.Langs {
		if i > 0 {
			sb.WriteString("/")
		}
		sb.WriteString(lang.String())
	}
	sb.WriteString(" feature; tried parsing as ")
	sb.WriteString(e.LangUsed.String())
	return sb.String()
}

func (p *Parser) posErr(pos Pos, format string, args ...any) {
	// for i, arg := range args {
	// 	if arg, ok := arg.(fmt.Stringer); ok && arg != _EOF {
	// 		args[i] = quotedToken(arg)
	// 	}
	// }
	p.errPass(ParseError{
		Filename:   p.f.Name,
		Pos:        pos,
		Text:       fmt.Sprintf(format, args...),
		Incomplete: p.tok == _EOF && p.Incomplete(),
	})
}

func (p *Parser) curErr(format string, args ...any) {
	p.posErr(p.pos, format, args...)
}

func (p *Parser) checkLang(pos Pos, langSet LangVariant, format string, a ...any) {
	if p.lang.in(langSet) {
		return
	}
	if langBashLike.in(langSet) {
		// If we're reporting an error because a feature is for bash-like funcs,
		// just mention "bash" rather than "bash/bats" for the sake of clarity.
		langSet &^= LangBats
	}
	p.errPass(LangError{
		Filename: p.f.Name,
		Pos:      pos,
		Feature:  fmt.Sprintf(format, a...),
		Langs:    slices.Collect(langSet.bits()),
		LangUsed: p.lang,
	})
}

func (p *Parser) stmts(yield func(*Stmt, error) bool, stops ...string) {
	gotEnd := true
loop:
	for p.tok != _EOF {
		newLine := p.got(_Newl)
		switch p.tok {
		case _LitWord:
			for _, stop := range stops {
				if p.val == stop {
					break loop
				}
			}
			if p.val == "}" {
				p.curErr(`%#q can only be used to close a block`, rightBrace)
			}
		case rightParen:
			if p.quote == subCmd {
				break loop
			}
		case bckQuote:
			if p.backquoteEnd() {
				break loop
			}
		case dblSemicolon, semiAnd, dblSemiAnd, semiOr:
			if p.quote == switchCase {
				break loop
			}
			p.curErr("%#q can only be used in a case clause", p.tok)
		}
		if !newLine && !gotEnd {
			p.curErr("statements must be separated by &, ; or a newline")
		}
		if p.tok == _EOF {
			break
		}
		s := p.getStmt(true, false, false)
		if s == nil {
			p.invalidStmtStart()
			break
		}
		gotEnd = s.Semicolon.IsValid()
		if !yield(s, p.err) {
			break
		}
	}
}

func (p *Parser) stmtList(stops ...string) ([]*Stmt, []Comment) {
	var stmts []*Stmt
	var last []Comment
	fn := func(s *Stmt, err error) bool {
		stmts = append(stmts, s)
		return true
	}
	p.stmts(fn, stops...)
	split := len(p.accComs)
	if p.tok == _LitWord && (p.val == "elif" || p.val == "else" || p.val == "fi") {
		// Split the comments, so that any aligned with an opening token
		// get attached to it. For example:
		//
		//     if foo; then
		//         # inside the body
		//     # document the else
		//     else
		//     fi
		// TODO(mvdan): look into deduplicating this with similar logic
		// in caseItems.
		for i, c := range slices.Backward(p.accComs) {
			if c.Pos().Col() != p.pos.Col() {
				break
			}
			split = i
		}
	}
	if split > 0 { // keep last nil if empty
		last = p.accComs[:split]
	}
	p.accComs = p.accComs[split:]
	return stmts, last
}

func (p *Parser) invalidStmtStart() {
	switch p.tok {
	case semicolon, and, or, andAnd, orOr, andPipe, andBang:
		p.curErr("%#q can only immediately follow a statement", p.tok)
	case rightParen:
		p.curErr("%#q can only be used to close a subshell", p.tok)
	default:
		p.curErr("%#q is not a valid start for a statement", p.tok)
	}
}

func (p *Parser) getWord() *Word {
	if w := p.wordAnyNumber(); len(w.Parts) > 0 && p.err == nil {
		return w
	}
	return nil
}

func (p *Parser) getLit() *Lit {
	if p.tok.isLit() {
		l := p.lit(p.pos, p.val)
		p.next()
		return l
	}
	return nil
}

func (p *Parser) wordParts(wps []WordPart) []WordPart {
	if p.quote == noState {
		p.quote = unquotedWordCont
		defer func() { p.quote = noState }()
	}
	for {
		p.enterNode()
		n := p.wordPart()
		p.leaveNode()
		if n == nil {
			if len(wps) == 0 {
				return nil // normalize empty lists into nil
			}
			return wps
		}
		wps = append(wps, n)
		if p.spaced {
			return wps
		}
	}
}

func (p *Parser) ensureNoNested(pos Pos) {
	if p.forbidNested {
		p.posErr(pos, "expansions not allowed in heredoc words")
	}
}

func (p *Parser) wordPart() WordPart {
	switch p.tok {
	case _Lit, _LitWord, _LitRedir:
		l := p.lit(p.pos, p.val)
		if p.quote == hdocBodyTabs && p.lang == LangZsh && p.val == "" && l.End().Line() > l.Pos().Line() {
			// The empty part anchors a continuation before body data.
			l.ValueEnd = l.ValuePos
		}
		p.next()
		return l
	case dollBrace:
		p.ensureNoNested(p.pos)
		switch p.r {
		case '|':
			p.checkLang(p.pos, langBashLike|LangMirBSDKorn, "`${|stmts;}`")
			fallthrough
		case ' ', '\t', '\n':
			p.checkLang(p.pos, langBashLike|LangMirBSDKorn, "`${ stmts;}`")
			cs := &CmdSubst{
				Left:     p.pos,
				TempFile: p.r != '|',
				ReplyVar: p.r == '|',
			}
			old := p.preNested(subCmdBraces)
			p.rune() // don't tokenize '|'
			p.next()
			cs.Stmts, cs.Last = p.stmtList("}")
			p.postNested(old)
			pos, ok := p.gotRsrv("}")
			if !ok {
				p.matchingErr(cs.Left, dollBrace, rightBrace)
			}
			cs.Right = pos
			return cs
		default:
			return p.paramExp()
		}
	case dollDblParen, dollBrack:
		p.ensureNoNested(p.pos)
		if p.tok == dollDblParen && p.err == nil && p.lang != LangPOSIX {
			return p.ambiguousParen()
		}
		return p.arithmExpansion()
	case dollParen:
		p.ensureNoNested(p.pos)
		return p.cmdSubst()
	case dollar:
		pe := p.paramExp()
		if pe == nil { // was not actually a parameter expansion, like: "foo$"
			l := p.lit(p.pos, "$")
			separate := p.zshDoubleQuoted() || p.zshSubscript && p.quote == dblQuotes
			separate = separate || p.lang == LangZsh && p.r == '(' && p.peek() == ')'
			if separate && (p.r == '(' || p.r == '[') && p.nextPos().Line() > p.pos.Line() {
				// Keep the continuation between the literal parts so the
				// printer can reproduce it without adding it to the value.
				l.ValueEnd = posAddCol(p.pos, 1)
			}
			p.next()
			return l
		}
		p.ensureNoNested(pe.Dollar)
		return pe
	case assgnParen:
		p.checkLang(p.pos, LangZsh, `%#q process substitutions`, p.tok)
		fallthrough
	case cmdIn, cmdOut:
		p.ensureNoNested(p.pos)
		ps := &ProcSubst{Op: ProcOperator(p.tok), OpPos: p.pos}
		old := p.preNested(subCmd)
		p.next()
		ps.Stmts, ps.Last = p.stmtList()
		p.postNested(old)
		ps.Rparen = p.matched(ps.OpPos, token(ps.Op), rightParen)
		return ps
	case sglQuote, dollSglQuote:
		sq := &SglQuoted{Left: p.pos, Dollar: p.tok == dollSglQuote}
		r := p.r
		for p.newQuotedLit(r); ; r = p.rune() {
			switch r {
			case '\\':
				if sq.Dollar {
					p.rune()
				}
			case '\'':
				sq.Right = p.nextPos()
				sq.Value = p.endLit()
				p.keepCRs(sq.Value)
				if sq.Dollar && p.crSplitHeredoc && p.unicodeHeredoc == nil {
					var nonASCIIUnicode bool
					_, _ = appendANSIQuoted(nil, sq.Value, &nonASCIIUnicode, p.lang == LangZsh)
					if nonASCIIUnicode {
						p.unicodeHeredoc = sq
					}
				}

				p.rune()
				p.next()
				return sq
			case escNewl:
				p.appendQuotedEscNewl()
			case runeEOF:
				p.tok = _EOF
				if p.recoverError() {
					sq.Right = recoveredPos
					return sq
				}
				p.quoteErr(sq.Pos(), sglQuote)
				return nil
			}
		}
	case dblQuote, dollDblQuote:
		if p.quote == dblQuotes {
			// p.tok == dblQuote, as "foo$" puts $ in the lit
			return nil
		}
		return p.dblQuoted()
	case bckQuote:
		if p.backquoteEnd() {
			return nil
		}
		p.ensureNoNested(p.pos)
		cs := &CmdSubst{Left: p.pos, Backquotes: true}
		doubleQuoted := p.quote == dblQuotes && !p.zshSubQuoted
		old := p.preNested(subCmdBckquo)
		mkshArithm := p.mkshArithm
		p.mkshArithm = false
		p.openBquotes++
		if doubleQuoted {
			p.openBquoteDbls++
		}

		// The lexer didn't call p.rune for us, so that it could have
		// the right p.openBquotes to properly handle backslashes.
		p.rune()

		p.next()
		cs.Stmts, cs.Last = p.stmtList()
		p.mkshArithm = mkshArithm
		if p.tok == bckQuote && p.lastBquoteEsc < p.openBquotes-1 {
			// e.g. found ` before the nested backquote \` was closed.
			p.tok = _EOF
			p.quoteErr(cs.Pos(), bckQuote)
		}
		p.postNested(old)
		p.openBquotes--
		if doubleQuoted {
			p.openBquoteDbls--
		}
		cs.Right = p.pos

		// Like above, the lexer didn't call p.rune for us.
		p.rune()
		if !p.got(bckQuote) {
			if p.recoverError() {
				cs.Right = recoveredPos
			} else {
				p.quoteErr(cs.Pos(), bckQuote)
			}
		}
		return cs
	case leftParen:
		if p.lang.in(LangZsh) && p.r != ')' {
			// Zsh glob qualifier like *(N) or .(:a); the only case where
			// ( immediately after a word is not a glob qualifier is ()
			// for a function declaration, which the parser handles earlier.
			pos := p.pos
			p.pos = p.nextPos()
			for p.newLit(p.r); p.r != runeEOF && p.r != ')'; p.rune() {
			}
			if p.r != ')' {
				p.tok = _EOF // we can only get here due to EOF
				p.matchingErr(pos, leftParen, rightParen)
			}
			p.rune()
			p.val = p.endLit()
			l := p.lit(pos, "("+p.val)
			p.next()
			return l
		}
		return nil
	case globQuest, globStar, globPlus, globAt, globExcl:
		p.checkLang(p.pos, langBashLike|LangMirBSDKorn, "extended globs")
		eg := &ExtGlob{Op: GlobOperator(p.tok), OpPos: p.pos}
		lparens := 1
		r := p.r
	globLoop:
		for p.newLit(r); ; r = p.rune() {
			switch r {
			case runeEOF:
				break globLoop
			case '(':
				lparens++
			case ')':
				if lparens--; lparens == 0 {
					break globLoop
				}
			}
		}
		eg.Pattern = p.lit(posAddCol(eg.OpPos, 2), p.endLit())
		p.rune()
		p.next()
		if lparens != 0 {
			p.matchingErr(eg.OpPos, token(eg.Op), rightParen)
		}
		return eg
	default:
		return nil
	}
}

func (p *Parser) arithmExpansion() *ArithmExp {
	ar := p.arithmExpansionBody()
	if !ar.Right.IsRecovered() {
		p.next()
	}
	return ar
}

func (p *Parser) arithmExpansionBody() *ArithmExp {
	left := p.tok
	ar := &ArithmExp{Left: p.pos, Bracket: left == dollBrack}
	if p.lang == LangMirBSDKorn && !ar.Bracket {
		old := p.mkshArithm
		p.mkshArithm = true
		defer func() { p.mkshArithm = old }()
	}
	old := p.preNested(arithmExpr)
	if !ar.Bracket && p.r == '(' {
		p.rune()
	}
	p.next()
	if p.got(hash) {
		p.checkLang(ar.Pos(), LangMirBSDKorn, "unsigned expressions")
		ar.Unsigned = true
	}
	ar.X = p.followArithm(left, ar.Left)
	if ar.Bracket {
		if p.tok != rightBrack {
			if p.recoverError() {
				ar.Right = recoveredPos
				return ar
			}
			p.arithmMatchingErr(ar.Left, dollBrack, rightBrack)
		}
		p.postNested(old)
		ar.Right = p.pos
	} else {
		ar.Right, ar.RightEnd = p.arithmClose(dollDblParen, ar.Left, old)
	}
	return ar
}

func (p *Parser) cmdSubst() *CmdSubst {
	cs := p.cmdSubstBody()
	if !cs.Right.IsRecovered() {
		p.next()
	}
	return cs
}

func (p *Parser) cmdSubstBody() *CmdSubst {
	cs := &CmdSubst{Left: p.pos}
	old := p.preNested(subCmd)
	p.zshGroup = p.zshGroupStart.IsValid() && p.zshGroupStart == cs.Left
	if p.zshGroup {
		p.zshGroupStart = Pos{}
	}
	p.next()
	cs.Stmts, cs.Last = p.stmtList()
	p.postNested(old)
	cs.Right = p.pos
	if p.tok != rightParen {
		if p.recoverError() {
			cs.Right = recoveredPos
		} else {
			p.matchingErr(cs.Left, dollParen, rightParen)
		}
	}
	return cs
}

func (p *Parser) dblQuoted() *DblQuoted {
	alloc := &struct {
		quoted DblQuoted
		parts  [1]WordPart
	}{
		quoted: DblQuoted{Left: p.pos, Dollar: p.tok == dollDblQuote},
	}
	q := &alloc.quoted
	old := p.quote
	oldSubQuoted := p.zshSubQuoted
	oldGroupQuoted := p.zshGroupQuoted
	// Within a subscript's own double quotes, Zsh leaves an escaped
	// double quote in the backquoted command for that command to parse.
	p.zshSubQuoted = old == zshSubPattern
	p.zshGroupQuoted = oldGroupQuoted || p.zshGroup
	p.quote = dblQuotes
	p.next()
	q.Parts = p.wordParts(alloc.parts[:0])
	p.quote = old
	p.zshSubQuoted = oldSubQuoted
	p.zshGroupQuoted = oldGroupQuoted
	q.Right = p.pos
	if !p.got(dblQuote) {
		if p.recoverError() {
			q.Right = recoveredPos
		} else {
			p.quoteErr(q.Pos(), dblQuote)
		}
	}
	return q
}

// paramExp parses a short or full parameter expansion, depending on whether
// [Parser.tok] is [dollar] or [dollBrace]. It returns nil if a [dollar] token
// does not form a valid parameter expansion, in which case it should be parsed
// as a literal.
func (p *Parser) paramExp() *ParamExp {
	old := p.quote
	if old != paramExpExp && old != paramExpRepl {
		keepCR := p.paramExpKeepCR
		p.paramExpKeepCR = old == dblQuotes
		defer func() { p.paramExpKeepCR = keepCR }()
	}
	oldZshParam := p.zshParam
	restore := func() {
		p.quote = old
		p.zshParam = oldZshParam
	}
	p.quote = runeByRune
	// [ParamExp.Short] means we are parsing $exp rather than ${exp}.
	pe := &ParamExp{
		Dollar: p.pos,
		Short:  p.tok == dollar,
	}
	zsh := p.lang.in(LangZsh)
	zshBraced := zsh && !pe.Short
	p.zshParam = oldZshParam || zshBraced
	if !pe.Short && p.r == '(' {
		p.checkLang(pe.Pos(), LangZsh, `parameter expansion flags`)
		// For now, for simplicity, we parse flags as just a literal.
		// In the future, parsing as a word is better for cases like
		// `${(ps.$sep.)val}`.
		lparen := p.nextPos()
		p.rune()
		p.pos = p.nextPos()
		for p.newLit(p.r); p.r != runeEOF && p.r != ')'; p.rune() {
		}
		p.val = p.endLit()
		if p.r != ')' {
			p.tok = _EOF // we can only get here due to EOF
			p.matchingErr(lparen, leftParen, rightParen)
		}
		pe.Flags = p.lit(p.pos, p.val)
		p.rune()
		p.skipEscNewl()
	}
	if zsh {
		p.zshParamOptions(pe)
	}
	var lengthPos Pos
	if zshBraced {
		switch p.r {
		case '#':
			lengthPos = p.nextPos()
			p.rune()
			if p.skipEscNewl() == '#' {
				hashPos := p.nextPos()
				p.rune()
				if p.skipEscNewl() == '}' {
					pe.Length = true
					pe.Param = p.singleRuneLit(hashPos, "#")
					break
				}
				// In ${##pattern}, the first # is the parameter and the
				// second begins a prefix-removal operator.
				pe.Param = p.singleRuneLit(lengthPos, "#")
				op := hash
				if p.r == '#' {
					op = dblHash
					p.rune()
				}
				return p.paramExpWithOp(pe, restore, hashPos, op)
			}
			pe.Length = paramNameRune(p.r) || strings.ContainsRune("*@?$-\"", p.r) ||
				p.r == ':' && p.peek() == '-'
			if !pe.Length {
				pe.Param = p.singleRuneLit(lengthPos, "#")
			}
		case '+':
			pos := p.nextPos()
			p.rune()
			if r := p.skipEscNewl(); r != runeEOF && !paramNameRune(r) {
				p.posErr(pos, "invalid parameter name after `+`")
			}
			pe.IsSet = true
		}
	} else if !pe.Short || zsh {
		// Prefixes, like ${#name} to get the length of a variable.
		// Note that zsh allows the short forms $#name and $+name too,
		// but not $%name nor $!name.
		switch p.r {
		case '#':
			lengthPos = p.nextPos()
			if pe.Short {
				pe.Length = p.shortParamNameStart()
				break
			}
			p.rune()
			r := p.skipEscNewl()
			if r != '#' {
				pe.Length = longParamNameStart(r)
				if !pe.Length {
					pe.Param = p.singleRuneLit(lengthPos, "#")
				}
				break
			}

			hashPos := p.nextPos()
			p.rune()
			if r := p.skipEscNewl(); r == '}' || r == runeEOF {
				// ${##} is the length of the argument count.
				pe.Length = true
				pe.Param = p.singleRuneLit(hashPos, "#")
				break
			}
			// The first hash is the special parameter; the next one
			// or two hashes form the prefix-removal operator.
			pe.Param = p.singleRuneLit(lengthPos, "#")
			op := hash
			if p.r == '#' {
				p.rune()
				op = dblHash
			}
			return p.paramExpWithOp(pe, restore, hashPos, op)
		case '%', '+':
			if pe.Short {
				if p.r == '+' && p.shortParamNameStart() {
					pe.IsSet = true
				}
				break
			}
			pos := p.nextPos()
			op := p.paramToken(p.r)
			if op == dblPerc || !longParamNameStart(p.skipEscNewl()) {
				p.posErr(pos, "invalid parameter name")
				return p.paramExpEnd(pe, restore)
			}
			if op == perc {
				p.checkLang(pe.Pos(), LangMirBSDKorn, "`${%%foo}`")
				pe.Width = true
			} else {
				p.checkLang(pe.Pos(), LangZsh, "`${+foo}`")
				pe.IsSet = true
			}
		case '!':
			if !pe.Short {
				pos := p.nextPos()
				p.rune()
				r := p.skipEscNewl()
				// In ${!-word}, the minus is an operator on $!.
				if r == '-' || !longParamNameStart(r) {
					pe.Param = p.singleRuneLit(pos, "!")
				} else {
					p.checkLang(pe.Pos(), langBashLike|LangMirBSDKorn, "`${!foo}`")
					pe.Excl = true
				}
			}
		}
	}
	if !zshBraced && !pe.Short && pe.Length && (p.r == '?' || p.r == '-') {
		// Decide between a length like ${#?} and a suffix like ${#?err}
		// using the next logical rune, after removing continuations.
		r, pos := p.r, p.nextPos()
		p.rune()
		if p.skipEscNewl() != '}' {
			pe.Length = false
			pe.Param = p.singleRuneLit(lengthPos, "#")
			op := quest
			if r == '-' {
				op = minus
			}
			return p.paramExpWithOp(pe, restore, pos, op)
		}
		pe.Param = p.singleRuneLit(pos, string(r))
	}
	if pe.Param == nil {
		if pe = p.paramExpParameter(pe, lengthPos, old == dblQuotes); pe == nil {
			restore()
			return nil // just "$"
		}
	}
	// In short mode, any indexing or suffixes is not allowed, and we don't require '}'.
	// Zsh is an exception: $foo[1] and $foo[1,3] are valid. Note that $1[x] does not qualify.
	if pe.Short {
		if p.lang.in(LangZsh) && p.r == '[' && (len(p.val) != 1 || !positionalRuneParam(p.val[0])) {
			p.pos = p.nextPos()
			p.rune()
			pe.Index = p.eitherIndex()
		}
		restore()
		p.next()
		return pe
	}
	// Index expressions like ${foo[1]}. Note that expansion suffixes can be combined,
	// like ${foo[@]//replace/with}.
	if !zshBraced || pe.Length || pe.IsSet {
		p.skipEscNewl()
	}
	if p.r == '[' {
		p.checkLang(p.nextPos(), langBashLike|LangMirBSDKorn|LangZsh, "arrays")
		// In zsh some of these like ${@[-1]} or ${*[1,3]} work,
		// so we don't do this sort of check at all.
		if !p.lang.in(LangZsh) && pe.Param != nil && !ValidName(pe.Param.Value) {
			p.posErr(p.nextPos(), "cannot index a special parameter name")
		}
		p.pos = p.nextPos()
		p.rune()
		pe.Index = p.eitherIndex()
	}
	tokRune := p.r
	p.pos = p.nextPos()
	// A continued colon operator must still be distinguished from a slice.
	p.tok = p.paramTokenJoining(p.r, !zshBraced || p.r == ':')
	if p.tok == rightBrace {
		pe.Rbrace = p.pos
		restore()
		p.next()
		return pe
	}
	if !zshBraced {
		p.skipEscNewl()
	}
	if p.tok != _EOF && !zshBraced && (pe.Length || pe.Width || pe.IsSet) {
		p.curErr("cannot combine multiple parameter expansion operators")
	}
	switch p.tok {
	case slash, dblSlash: // pattern search and replace
		p.checkLang(p.pos, langBashLike|LangMirBSDKorn|LangZsh, "search and replace")
		pe.Repl = &Replace{All: p.tok == dblSlash}
		p.quote = paramExpRepl
		p.next()
		pe.Repl.Orig = p.getWord()
		p.quote = paramExpExp
		if p.got(slash) {
			pe.Repl.With = p.getWord()
		}
	case colon: // slicing
		if p.lang.in(LangZsh) && (p.r == '&' || asciiLetter(p.r)) {
			pos := p.pos
		loop:
			for p.newLit(p.r); ; p.rune() {
				switch p.r {
				case runeEOF:
					p.tok = _EOF
					p.matchingErr(pe.Dollar, dollBrace, rightBrace)
					break loop
				case '}':
					pe.Modifiers = append(pe.Modifiers, p.lit(pos, p.endLit()))
					pe.Rbrace = p.nextPos()
					p.rune()
					break loop
				case ':':
					pe.Modifiers = append(pe.Modifiers, p.lit(pos, p.endLit()))
					p.rune()
					pos = p.nextPos()
					p.newLit(p.r)
				}
			}
			restore()
			p.next()
			return pe
		}
		p.checkLang(p.pos, langBashLike|LangMirBSDKorn|LangZsh, "slicing")
		pe.Slice = &Slice{}
		colonPos := p.pos
		p.quote = paramExpSlice
		if p.next(); p.tok != colon {
			pe.Slice.Offset = p.followArithm(colon, colonPos)
		}
		colonPos = p.pos
		if p.got(colon) {
			pe.Slice.Length = p.followArithm(colon, colonPos)
		}
		// Need to use a different matched style so arithm errors
		// get reported correctly
		restore()
		pe.Rbrace = p.pos
		p.matchedArithm(pe.Dollar, dollBrace, rightBrace)
		return pe
	case caret, dblCaret, comma, dblComma: // upper/lower case
		p.checkLang(p.pos, langBashLike, "this expansion operator")
		if pe.Param != nil {
			switch pe.Param.Value {
			case "#", "?", "-":
				p.curErr("cannot apply a case operator to parameter %#q", pe.Param.Value)
			}
		}
		pe.Exp = p.paramExpExp()
	case at, star:
		switch {
		case p.tok == star && !pe.Excl:
			p.curErr("not a valid parameter expansion operator: %#q", p.tok)
		case pe.Excl && p.r == '}':
			p.checkLang(pe.Pos(), langBashLike, "`${!foo%s}`", p.tok)
			pe.Names = ParNamesOperator(p.tok)
			p.next()
		case p.tok == at:
			p.checkLang(p.pos, langBashLike|LangMirBSDKorn, "this expansion operator")
			fallthrough
		default:
			pe.Exp = p.paramExpExp()
		}
	case plus, colPlus, minus, colMinus, quest, colQuest, assgn, colAssgn,
		perc, dblPerc, hash, dblHash, colHash, colPipe, colStar:
		pe.Exp = p.paramExpExp()
	case _EOF:
	default:
		if paramNameRune(tokRune) {
			if pe.Param != nil {
				p.curErr("%#q cannot be followed by a word", pe.Param.Value)
			} else {
				p.curErr("nested parameter expansion cannot be followed by a word")
			}
		} else {
			p.curErr("not a valid parameter expansion operator: %#q", string(tokRune))
		}
	}
	return p.paramExpEnd(pe, restore)
}

func (p *Parser) paramExpWithOp(pe *ParamExp, restore func(), pos Pos, op token) *ParamExp {
	p.pos, p.tok = pos, op
	pe.Exp = p.paramExpExp()
	return p.paramExpEnd(pe, restore)
}

func (p *Parser) paramExpEnd(pe *ParamExp, restore func()) *ParamExp {
	if p.tok != _EOF && p.tok != rightBrace {
		if !p.zshParam {
			p.skipEscNewl()
		}
		p.tok = p.paramTokenJoining(p.r, !p.zshParam)
	}
	restore()
	pe.Rbrace = p.matched(pe.Dollar, dollBrace, rightBrace)
	return pe
}

func (p *Parser) zshParamOptions(pe *ParamExp) {
	// Zsh-only prefixes that change how the parameter is expanded.
	// They may appear in any combination, like ${=^name}.
	// Doubling the rune (${==a}, ${~~a}, ${^^a}) forces the option off.
zshPrefixLoop:
	for {
		var field *OptState
		switch p.r {
		case '=':
			field = &pe.Split
		case '~':
			field = &pe.GlobSubst
		case '^':
			field = &pe.RcExpand
		default:
			break zshPrefixLoop
		}
		if !pe.Short {
			prefix := p.r
			p.rune()
			*field = OptOn
			if p.skipEscNewl() == prefix {
				p.rune()
				p.skipEscNewl()
				*field = OptOff
			}
			continue
		}
		next, after := p.peekTwo()
		state := OptOn
		check := next
		if rune(next) == p.r {
			state = OptOff
			check = after
		}
		if check == utf8.RuneSelf || check == '}' {
			break zshPrefixLoop
		}
		// For the short form, only treat as a prefix if followed by something
		// that could start a parameter name or another zsh prefix.
		if check != '=' && check != '~' && check != '^' &&
			!paramNameStartRune(check) {
			break zshPrefixLoop
		}
		if state == OptOff {
			p.rune() // consume the first of the doubled pair
		}
		p.rune()
		*field = state
	}
}

func longParamNameStart(r rune) bool {
	return paramNameStartRune(r) || r == '"' || r == runeEOF
}

// shortParamNameStart reports whether a short Zsh parameter name starts
// after its prefix rune, consuming the prefix if so.
func (p *Parser) shortParamNameStart() bool {
	if paramNameStartRune(p.peek()) {
		p.rune()
		return true
	}
	return false
}

func (p *Parser) nestedParameterStart(pe *ParamExp, doubleQuoted bool) (left token, quotePos, dollarPos Pos) {
	if pe.Short {
		return illegalTok, Pos{}, Pos{}
	}
	if p.r == '"' {
		quotePos = p.nextPos()
		p.rune()
		if p.zshParam {
			p.skipEscNewl()
		}
	}
	if p.r != '$' {
		if quotePos.IsValid() {
			return dollar, quotePos, Pos{}
		}
		return illegalTok, Pos{}, Pos{}
	}
	opener := rune(p.peek())
	multiple := false
	if p.zshParam && !quotePos.IsValid() && opener == '\\' {
		// Consume the dollar once, even when it turns out to be the
		// special parameter rather than the start of a nested expansion.
		dollarPos = p.nextPos()
		opener = p.rune()
		if opener == escNewl {
			opener = p.rune()
			multiple = opener == escNewl
			opener = p.skipEscNewl()
			if doubleQuoted && !p.zshGroupQuoted && opener != '[' {
				return illegalTok, quotePos, dollarPos
			}
		}
	}
	switch opener {
	case '{', '(', '[':
		if opener == '[' && (!p.zshParam || !pe.Length) {
			break
		}
		p.pos = p.nextPos()
		if dollarPos.IsValid() {
			p.pos = dollarPos
		}
		p.checkLang(p.pos, LangZsh, "nested parameter expansions")
		if p.err != nil {
			return illegalTok, Pos{}, Pos{} // xxx given that we overwrite p.tok below
		}
		if !dollarPos.IsValid() {
			p.rune()
		}
		switch opener {
		case '{':
			p.rune()
			p.skipEscNewl()
			left = dollBrace
		case '[':
			p.rune()
			left = dollBrack
		case '(':
			if multiple && !doubleQuoted && !p.zshGroupQuoted {
				p.zshGroupStart = p.pos
				p.rune()
				left = dollParen
			} else {
				left = p.dollarParen()
			}
		}
	}
	return left, quotePos, dollarPos
}

func (p *Parser) paramExpParameter(pe *ParamExp, lengthPos Pos, doubleQuoted bool) *ParamExp {
	// Check for Zsh nested parameter expressions like ${(f)"$(foo)"}.
	if left, quotePos, dollarPos := p.nestedParameterStart(pe, doubleQuoted); left != illegalTok {
		var wp WordPart
		switch p.tok = left; p.tok {
		case dollBrace: // ${#${nested parameter}}
			p.enterNode()
			wp = p.paramExp()
			p.leaveNode()
		case dollParen: // ${#$(nested command)}
			wp = p.cmdSubst()
		case dollDblParen, dollBrack:
			p.enterNode()
			wp = p.wordPart()
			p.leaveNode()
		default: // dollar
			p.posErr(pe.Pos(), "invalid nested parameter expansion")
		}
		if quotePos.IsValid() {
			if p.r != '"' {
				p.tok = p.paramToken(p.r)
				if p.tok == illegalTok {
					p.posErr(pe.Pos(), "invalid nested parameter expansion")
				} else {
					p.quoteErr(quotePos, dblQuote)
				}
			}
			pe.NestedParam = &DblQuoted{
				Left:  quotePos,
				Right: p.nextPos(),
				Parts: []WordPart{wp},
			}
			p.rune()
		} else {
			pe.NestedParam = wp
		}
		return pe
	} else if dollarPos.IsValid() {
		pe.Param = p.singleRuneLit(dollarPos, "$")
		return pe
	}
	// The parameter name itself, like $foo or $?.
	switch p.r {
	case '?', '-':
		if pe.Short && pe.Length && p.peek() != '}' {
			pe.Length = false
			pe.Param = p.singleRuneLit(lengthPos, "#")
			break
		}
		fallthrough
	case '@', '*', '#', '!', '$':
		r, pos := p.r, p.nextPos()
		p.rune()
		pe.Param = p.singleRuneLit(pos, string(r))
	default:
		// Note that $1a is equivalent to ${1}a, but ${1a} is not.
		// POSIX Shell says the latter is unspecified behavior, so match Bash's behavior.
		pos := p.nextPos()
		if pe.Short && singleRuneParam(p.r) {
			p.val = string(p.r)
			p.rune()
			if p.zshParam {
				pe.Param = p.lit(pos, p.val)
			} else {
				pe.Param = p.singleRuneLit(pos, p.val)
			}
			return pe
		} else {
			for p.newLit(p.r); p.r != runeEOF; p.rune() {
				if !paramNameRune(p.r) && p.r != escNewl {
					break
				}
			}
			p.val = p.endLit()
			if !numberLiteral(p.val) && !ValidName(p.val) {
				if pe.Short {
					return nil // just "$"
				}
				if p.lang.in(LangZsh) && p.val == "" {
					// Zsh allows omitting the parameter name, e.g. ${:-word}.
					return pe
				}
				p.posErr(pos, "invalid parameter name")
			}
		}
		pe.Param = p.lit(pos, p.val)
	}
	return pe
}

func (p *Parser) singleRuneLit(pos Pos, value string) *Lit {
	lit := p.lit(pos, value)
	lit.ValueEnd = posAddCol(pos, len(value))
	return lit
}

func (p *Parser) paramExpExp() *Expansion {
	op := ParExpOperator(p.tok)
	switch op {
	case MatchEmpty, ArrayExclude, ArrayIntersect:
		p.checkLang(p.pos, LangZsh, "${name%sarg}", op)
	}
	p.quote = paramExpExp
	p.next()
	if op == OtherParamOps {
		if !p.tok.isLit() {
			p.curErr("@ expansion operator requires a literal")
		}
		switch p.val {
		case "a", "k", "u", "A", "E", "K", "L", "P", "U":
			p.checkLang(p.pos, langBashLike, "this expansion operator")
		case "#":
			p.checkLang(p.pos, LangMirBSDKorn, "this expansion operator")
		case "Q":
		default:
			p.curErr("invalid @ expansion operator %#q", p.val)
		}
	}
	return &Expansion{Op: op, Word: p.getWord()}
}

func (p *Parser) eitherIndex() ArithmExpr {
	old := p.quote
	lpos := p.pos
	p.quote = paramExpArithm
	p.next()
	if p.tok == star || p.tok == at {
		p.tok, p.val = _LitWord, p.tok.String()
	}
	expr := p.followArithm(leftBrack, lpos)
	p.quote = old
	p.matchedArithm(lpos, leftBrack, rightBrack)
	return expr
}

func (p *Parser) zshSubFlags() *FlagsArithm {
	zf := &FlagsArithm{}
	// Lex flags as raw text, like paramExp does for ${(flags)...}.
	lparen := p.pos
	old := p.quote
	p.quote = runeByRune
	p.pos = p.nextPos()
	for p.newLit(p.r); p.r != runeEOF && p.r != ')'; p.rune() {
	}
	p.val = p.endLit()
	if p.r != ')' {
		p.tok = _EOF
		p.matchingErr(lparen, leftParen, rightParen)
	}
	zf.Flags = p.lit(p.pos, p.val)
	oldSubscript := p.zshSubscript
	p.zshSubscript = true
	p.rune()
	// Nested parameter expansions can have their own flagged subscripts.
	oldBrackets, oldParens := p.zshSubBrackets, p.zshSubParens
	p.quote, p.zshSubBrackets, p.zshSubParens = zshSubPattern, 0, 0
	p.next()
	if word := p.getWord(); word != nil {
		zf.X = word
	}
	p.quote, p.zshSubBrackets, p.zshSubParens = old, oldBrackets, oldParens
	p.zshSubscript = oldSubscript
	return zf
}

func (p *Parser) stopToken() bool {
	switch p.tok {
	case _EOF, _Newl, semicolon, and, or, andAnd, orOr, orAnd, andPipe, andBang,
		dblSemicolon, semiAnd, dblSemiAnd, semiOr, rightParen:
		return true
	case bckQuote:
		return p.backquoteEnd()
	}
	return false
}

func (p *Parser) backquoteEnd() bool {
	return p.lastBquoteEsc < p.openBquotes
}

// ValidName returns whether val is a valid name as per the POSIX spec.
func ValidName(val string) bool {
	if val == "" {
		return false
	}
	for i, r := range val {
		switch {
		case asciiLetter(r), r == '_':
		case i > 0 && asciiDigit(r):
		default:
			return false
		}
	}
	return true
}

func numberLiteral[T string | []byte](val T) bool {
	if len(val) == 0 {
		return false
	}
	for _, r := range string(val) {
		if !asciiDigit(r) {
			return false
		}
	}
	return true
}

func (p *Parser) hasValidIdent() bool {
	if !p.tok.isLit() {
		return false
	}
	if end := p.eqlOffs; end > 0 {
		if p.val[end-1] == '+' && p.lang.in(langBashLike|LangMirBSDKorn|LangZsh) {
			end-- // a+=x
		}
		if ValidName(p.val[:end]) {
			return true
		}
	} else if !ValidName(p.val) {
		return false // *[i]=x
	}
	return p.r == '[' // a[i]=x
}

func (p *Parser) getAssign(needEqual bool) *Assign {
	as := &Assign{}
	if p.eqlOffs > 0 { // foo=bar
		nameEnd := p.eqlOffs
		if p.lang.in(langBashLike|LangMirBSDKorn|LangZsh) && p.val[p.eqlOffs-1] == '+' {
			// a+=b
			as.Append = true
			nameEnd--
		}
		as.Name = p.lit(p.pos, p.val[:nameEnd])
		// since we're not using the entire p.val
		as.Name.ValueEnd = posAddCol(as.Name.ValuePos, nameEnd)
		left := p.lit(posAddCol(p.pos, 1), p.val[p.eqlOffs+1:])
		if left.Value != "" {
			left.ValuePos = posAddCol(left.ValuePos, p.eqlOffs)
			as.Value = p.wordOne(left)
		}
		p.next()
	} else { // foo[x]=bar
		as.Name = p.lit(p.pos, p.val)
		// hasValidIdent already checks p.r is '['
		p.rune()
		p.pos = posAddCol(p.pos, 1)
		as.Index = p.eitherIndex()
		if p.spaced || p.stopToken() {
			if needEqual {
				p.followErr(as.Pos(), "a[b]", assgn)
			} else {
				as.Naked = true
				return as
			}
		}
		if p.tok == assgnParen {
			if !p.lang.in(LangZsh) {
				p.curErr("arrays cannot be nested")
				return nil
			}
			// zsh allows a[i]=(values...).
			// assgnParen consumed both '=' and '(',
			// so rewrite as leftParen for array parsing below.
			p.tok = leftParen
			p.pos = posAddCol(p.pos, 1)
		} else {
			if len(p.val) > 0 && p.val[0] == '+' {
				as.Append = true
				p.val = p.val[1:]
				p.pos = posAddCol(p.pos, 1)
			}
			if len(p.val) < 1 || p.val[0] != '=' {
				if as.Append {
					p.followErr(as.Pos(), "a[b]+", assgn)
				} else {
					p.followErr(as.Pos(), "a[b]", assgn)
				}
				return nil
			}
			p.pos = posAddCol(p.pos, 1)
			p.val = p.val[1:]
			if p.val == "" {
				p.next()
			}
		}
	}
	if p.spaced || p.stopToken() {
		return as
	}
	if as.Value == nil && p.tok == leftParen {
		p.checkLang(p.pos, langBashLike|LangMirBSDKorn|LangZsh, "arrays")
		as.Array = &ArrayExpr{Lparen: p.pos}
		newQuote := p.quote
		if p.lang.in(langBashLike | LangZsh) {
			newQuote = arrayElems
		}
		old := p.preNested(newQuote)
		p.next()
		p.got(_Newl)
		for p.tok != _EOF && p.tok != rightParen {
			ae := &ArrayElem{}
			ae.Comments, p.accComs = p.accComs, nil
			if p.tok == leftBrack {
				left := p.pos
				ae.Index = p.eitherIndex()
				if p.tok == assgnParen {
					p.curErr("arrays cannot be nested")
					return nil
				}
				p.follow(left, `[x]`, assgn)
			}
			if ae.Value = p.getWord(); ae.Value == nil {
				switch p.tok {
				case _Newl, rightParen, leftBrack:
					// TODO: support [index]=[
				default:
					p.curErr("array element values must be words")
					return nil
				}
			}
			if len(p.accComs) > 0 {
				c := p.accComs[0]
				if c.Pos().Line() == ae.End().Line() {
					ae.Comments = append(ae.Comments, c)
					p.accComs = p.accComs[1:]
				}
			}
			as.Array.Elems = append(as.Array.Elems, ae)
			p.got(_Newl)
		}
		as.Array.Last, p.accComs = p.accComs, nil
		p.postNested(old)
		as.Array.Rparen = p.matched(as.Array.Lparen, leftParen, rightParen)
	} else if w := p.getWord(); w != nil {
		if as.Value == nil {
			as.Value = w
		} else {
			as.Value.Parts = append(as.Value.Parts, w.Parts...)
		}
	}
	return as
}

func (p *Parser) peekRedir() bool {
	switch p.tok {
	case _LitRedir, rdrOut, appOut, rdrIn, rdrInOut, dplIn, dplOut,
		rdrClob, appClob, hdoc, dashHdoc, wordHdoc,
		rdrAll, rdrAllClob, appAll, appAllClob:
		return true
	}
	return false
}

func (p *Parser) doRedirect(s *Stmt) {
	var r *Redirect
	if s.Redirs == nil {
		var alloc struct {
			redirs [4]*Redirect
			redir  Redirect
		}
		s.Redirs = alloc.redirs[:0]
		r = &alloc.redir
		s.Redirs = append(s.Redirs, r)
	} else {
		r = &Redirect{}
		s.Redirs = append(s.Redirs, r)
	}
	r.N = p.getLit()
	if r.N != nil && r.N.Value[0] == '{' {
		p.checkLang(r.N.Pos(), langBashLike|LangZsh, "`{varname}` redirects")
	}
	r.Op, r.OpPos = RedirOperator(p.tok), p.pos
	switch r.Op {
	case RdrAll, AppAll:
		p.checkLang(p.pos, langBashLike|LangMirBSDKorn|LangZsh, "%#q redirects", r.Op)
	case AppClob, RdrAllClob, AppAllClob:
		p.checkLang(p.pos, LangZsh, "%#q redirects", r.Op)
	}
	switch r.Op {
	case Hdoc, DashHdoc:
		old := p.quote
		p.quote, p.forbidNested = hdocWord, true
		p.next()
		r.Word = p.followWordTok(token(r.Op), r.OpPos)
		if r.Word != nil {
			p.heredocs = append(p.heredocs, r)
		}
		p.quote, p.forbidNested = old, false
		if p.tok == _Newl {
			if len(p.accComs) > 0 {
				c := p.accComs[0]
				if c.Pos().Line() == s.End().Line() {
					s.Comments = append(s.Comments, c)
					p.accComs = p.accComs[1:]
				}
			}
			p.doHeredocs()
		}
	default:
		p.next()
		if r.Op == WordHdoc {
			p.checkLang(r.OpPos, langBashLike|LangMirBSDKorn|LangZsh, "herestrings")
		}
		r.Word = p.followWordTok(token(r.Op), r.OpPos)
	}
}

func (p *Parser) getStmt(readEnd, binCmd, fnBody bool, prefix ...*Lit) *Stmt {
	defer func(n int) { p.openNodes = n }(p.openNodes)
	if !binCmd {
		// A list element is not charged separately from the list's statement;
		// see the loop below.
		p.enterNode()
	}
	pos, ok := p.gotRsrv("!")
	s := &Stmt{Position: pos}
	if ok {
		s.Negated = true
		if p.stopToken() {
			p.posErr(s.Pos(), `%#q cannot form a statement alone`, exclMark)
		}
		if _, ok := p.gotRsrv("!"); ok {
			p.posErr(s.Pos(), `cannot negate a command multiple times`)
		}
	}
	if s = p.gotStmtPipe(s, false, prefix...); s == nil || p.err != nil {
		return nil
	}
	// instead of using recursion, iterate manually
	for p.tok == andAnd || p.tok == orOr {
		if binCmd {
			// left associativity: in a list of BinaryCmds, the
			// right recursion should only read a single element
			return s
		}
		// Each operator nests the syntax tree one level deeper, but the parser
		// does not recurse: every element is parsed at the depth of the list
		// statement, so a long list costs no more than its deepest element.
		b := &BinaryCmd{
			OpPos: p.pos,
			Op:    BinCmdOperator(p.tok),
			X:     s,
		}
		p.next()
		p.got(_Newl)
		b.Y = p.getStmt(false, true, false)
		if b.Y == nil || p.err != nil {
			if p.recoverError() {
				b.Y = &Stmt{Position: recoveredPos}
			} else {
				p.followErr(b.OpPos, b.Op, noQuote("a statement"))
				return nil
			}
		}
		s = &Stmt{Position: s.Position}
		s.Cmd = b
		s.Comments, b.X.Comments = b.X.Comments, nil
	}
	if readEnd {
		switch p.tok {
		case semicolon:
			s.Semicolon = p.pos
			p.next()
		case and:
			s.Semicolon = p.pos
			p.next()
			s.Background = true
		case orAnd:
			s.Semicolon = p.pos
			p.next()
			s.Coprocess = true
		case andPipe, andBang:
			s.Semicolon = p.pos
			p.next()
			s.Disown = true
		}
	}
	if len(p.accComs) > 0 && !binCmd && !fnBody {
		c := p.accComs[0]
		if c.Pos().Line() == s.End().Line() {
			s.Comments = append(s.Comments, c)
			p.accComs = p.accComs[1:]
		}
	}
	return s
}

func (p *Parser) gotStmtPipe(s *Stmt, binCmd bool, prefix ...*Lit) *Stmt {
	s.Comments, p.accComs = p.accComs, nil
	if len(prefix) > 0 {
		s.Position = prefix[0].Pos()
		p.callExpr(s, p.wordOne(prefix[0]), false, prefix[1:]...)
		return p.finishStmtPipe(s, binCmd, 0)
	}
	for p.peekRedir() {
		p.doRedirect(s)
	}
	redirsStart := len(s.Redirs)
	switch p.tok {
	case _LitWord:
		switch p.val {
		case "{":
			p.block(s)
		case "{}":
			// Zsh treats closing braces in a special way, allowing this.
			if p.lang.in(LangZsh) {
				s.Cmd = &Block{Lbrace: p.pos, Rbrace: posAddCol(p.pos, 1)}
				p.next()
			}
		case "if":
			p.ifClause(s)
		case "while", "until":
			// TODO(zsh): "repeat"
			p.whileClause(s, p.val == "until")
		case "for":
			p.forClause(s)
		case "case":
			p.caseClause(s)
		// TODO(zsh): { try-list } "always" { always-list }
		case "}":
			p.curErr(`%#q can only be used to close a block`, rightBrace)
		case "then", "elif":
			p.curErr("%#q can only be used in an `if`", p.val)
		case "fi":
			p.curErr("%#q can only be used to end an `if`", p.val)
		case "do":
			p.curErr(`%#q can only be used in a loop`, p.val)
		case "done":
			p.curErr(`%#q can only be used to end a loop`, p.val)
		case "esac":
			p.curErr("%#q can only be used to end a `case`", p.val)
		case "!":
			if !s.Negated {
				p.curErr(`%#q can only be used in full statements`, exclMark)
				break
			}
		case "[[":
			if p.lang.in(langBashLike | LangMirBSDKorn | LangZsh) {
				p.testClause(s)
			}
		case "]]":
			if p.lang.in(langBashLike | LangMirBSDKorn | LangZsh) {
				p.curErr(`%#q can only be used to close a test`, dblRightBrack)
			}
		case "let":
			if p.lang.in(langBashLike | LangMirBSDKorn | LangZsh) {
				p.letClause(s)
			}
		case "function":
			if p.lang.in(langBashLike | LangMirBSDKorn | LangZsh) {
				p.bashFuncDecl(s)
			}
		case "declare":
			if p.lang.in(langBashLike | LangZsh) { // Note that mksh lacks this one.
				p.declClause(s)
			}
		case "local", "export", "readonly", "typeset", "nameref":
			if p.lang.in(langBashLike | LangMirBSDKorn | LangZsh) {
				p.declClause(s)
			}
		case "time":
			if p.lang.in(langBashLike | LangMirBSDKorn | LangZsh) {
				p.timeClause(s)
			}
		case "coproc":
			if p.lang.in(langBashLike) { // Note that mksh lacks this one.
				p.coprocClause(s)
			}
		case "select":
			if p.lang.in(langBashLike | LangMirBSDKorn | LangZsh) {
				p.selectClause(s)
			}
		case "@test":
			if p.lang.in(LangBats) {
				p.testDecl(s)
			}
		}
		if s.Cmd != nil {
			break
		}
		if p.hasValidIdent() {
			p.callExpr(s, nil, true)
			break
		}
		name := p.lit(p.pos, p.val)
		p.next()
		// In zsh, ( after a word is a glob qualifier unless followed
		// immediately by ), which is the func declaration syntax.
		if p.tok == leftParen && (!p.lang.in(LangZsh) || p.r == ')') {
			if p.lang == LangZsh &&
				p.zshBareFuncDecl(s, []*Word{p.wordOne(name)}) {
				break
			}
			p.next()
			p.follow(name.ValuePos, "foo(", rightParen)
			if p.lang.in(LangPOSIX) && !ValidName(name.Value) {
				p.posErr(name.Pos(), "invalid func name")
			}
			p.funcDecl(s, name.ValuePos, false, true, nil, nil, name)
		} else {
			w := p.wordOne(name)
			if p.lang.in(LangZsh) && !p.spaced {
				w.Parts = append(w.Parts, p.wordParts(nil)...)
			}
			p.callExpr(s, w, false)
		}
	case bckQuote:
		if p.backquoteEnd() {
			break
		}
		fallthrough
	case _Lit, dollBrace, dollDblParen, dollParen, dollar, cmdIn, assgnParen, cmdOut,
		sglQuote, dollSglQuote, dblQuote, dollDblQuote, dollBrack,
		globQuest, globStar, globPlus, globAt, globExcl:
		if p.hasValidIdent() {
			p.callExpr(s, nil, true)
			break
		}
		w := p.wordAnyNumber()
		if p.tok == leftParen && !p.lang.in(LangZsh) {
			p.next()
			p.posErr(w.Pos(), "invalid func name")
		}
		p.callExpr(s, w, false)
	case leftParen:
		if p.r == ')' {
			p.rune()
			fpos := p.pos
			p.next()
			if p.tok == _LitWord && p.val == "{" {
				p.checkLang(fpos, LangZsh, "anonymous functions")
			}
			p.funcDecl(s, fpos, false, true, nil, nil)
			break
		}
		p.subshell(s)
	case dblLeftParen:
		p.arithmExpCmd(s)
	}
	return p.finishStmtPipe(s, binCmd, redirsStart)
}

func (p *Parser) finishStmtPipe(s *Stmt, binCmd bool, redirsStart int) *Stmt {
	if s.Cmd == nil && len(s.Redirs) == 0 {
		return nil // no statement found
	}
	if redirsStart > 0 && s.Cmd != nil {
		if _, ok := s.Cmd.(*CallExpr); !ok {
			p.checkLang(s.Pos(), LangZsh, "redirects before compound commands")
		}
	}
	for p.peekRedir() {
		p.doRedirect(s)
	}
	// instead of using recursion, iterate manually
	for p.tok == or || p.tok == orAnd {
		if binCmd {
			// left associativity: in a list of BinaryCmds, the
			// right recursion should only read a single element
			return s
		}
		if p.tok == orAnd && p.lang.in(LangMirBSDKorn) {
			// No need to check for LangPOSIX, as on that language
			// we parse |& as two tokens.
			break
		}
		// As with lists in getStmt, every element of a pipeline is parsed
		// at the depth of the pipeline itself.
		b := &BinaryCmd{OpPos: p.pos, Op: BinCmdOperator(p.tok), X: s}
		p.next()
		p.got(_Newl)
		if b.Y = p.gotStmtPipe(&Stmt{Position: p.pos}, true); b.Y == nil || p.err != nil {
			if p.recoverError() {
				b.Y = &Stmt{Position: recoveredPos}
			} else {
				p.followErr(b.OpPos, b.Op, noQuote("a statement"))
				break
			}
		}
		s = &Stmt{Position: s.Position}
		s.Cmd = b
		s.Comments, b.X.Comments = b.X.Comments, nil
		// in "! x | y", the bang applies to the entire pipeline
		s.Negated = b.X.Negated
		b.X.Negated = false
	}
	return s
}

func (p *Parser) subshell(s *Stmt) {
	sub := &Subshell{Lparen: p.pos}
	// A subshell shares the surrounding pending heredocs, unlike a command
	// substitution. Its next newline must still consume those document bodies.
	old := p.quote
	p.quote = subCmd
	p.next()
	sub.Stmts, sub.Last = p.followStmts("(", sub.Lparen)
	p.quote = old
	sub.Rparen = p.matched(sub.Lparen, leftParen, rightParen)
	s.Cmd = sub
}

func (p *Parser) arithmExpCmd(s *Stmt) {
	ar := &ArithmCmd{Left: p.pos}
	old := p.preNested(arithmExprCmd)
	p.next()
	if p.got(hash) {
		p.checkLang(ar.Pos(), LangMirBSDKorn, "unsigned expressions")
		ar.Unsigned = true
	}
	ar.X = p.followArithm(dblLeftParen, ar.Left)
	ar.Right, _ = p.arithmEnd(dblLeftParen, ar.Left, old)
	s.Cmd = ar
}

func (p *Parser) block(s *Stmt) {
	b := &Block{Lbrace: p.pos}
	p.next()
	b.Stmts, b.Last = p.followStmts("{", b.Lbrace, "}")
	if pos, ok := p.gotRsrv("}"); ok {
		b.Rbrace = pos
	} else if p.recoverError() {
		b.Rbrace = recoveredPos
	} else {
		p.matchingErr(b.Lbrace, leftBrace, rightBrace)
	}
	s.Cmd = b
}

func (p *Parser) ifClause(s *Stmt) {
	rootIf := &IfClause{Position: p.pos}
	p.next()
	rootIf.Cond, rootIf.CondLast = p.followStmts("if", rootIf.Position, "then")
	rootIf.ThenPos = p.followRsrv(rootIf.Position, "if <cond>", "then")
	rootIf.Then, rootIf.ThenLast = p.followStmts("then", rootIf.ThenPos, "fi", "elif", "else")
	curIf := rootIf
	defer func(n int) { p.openNodes = n }(p.openNodes)
	for p.tok == _LitWord && p.val == "elif" {
		// Each elif nests the syntax tree one level deeper.
		p.enterNode()
		elf := &IfClause{Position: p.pos}
		curIf.Last = p.accComs
		p.accComs = nil
		p.next()
		elf.Cond, elf.CondLast = p.followStmts("elif", elf.Position, "then")
		elf.ThenPos = p.followRsrv(elf.Position, "elif <cond>", "then")
		elf.Then, elf.ThenLast = p.followStmts("then", elf.ThenPos, "fi", "elif", "else")
		curIf.Else = elf
		curIf = elf
	}
	if elsePos, ok := p.gotRsrv("else"); ok {
		curIf.Last = p.accComs
		p.accComs = nil
		els := &IfClause{Position: elsePos}
		els.Then, els.ThenLast = p.followStmts("else", els.Position, "fi")
		curIf.Else = els
		curIf = els
	}
	curIf.Last = p.accComs
	p.accComs = nil
	rootIf.FiPos = p.stmtEnd(rootIf, "if", "fi")
	for els := rootIf.Else; els != nil; els = els.Else {
		// All the nested IfClauses share the same FiPos.
		els.FiPos = rootIf.FiPos
	}
	s.Cmd = rootIf
}

func (p *Parser) whileClause(s *Stmt, until bool) {
	wc := &WhileClause{WhilePos: p.pos, Until: until}
	rsrv := "while"
	rsrvCond := "while <cond>"
	if wc.Until {
		rsrv = "until"
		rsrvCond = "until <cond>"
	}
	p.next()
	wc.Cond, wc.CondLast = p.followStmts(rsrv, wc.WhilePos, "do")
	wc.DoPos = p.followRsrv(wc.WhilePos, rsrvCond, "do")
	wc.Do, wc.DoLast = p.followStmts("do", wc.DoPos, "done")
	wc.DonePos = p.stmtEnd(wc, rsrv, "done")
	s.Cmd = wc
}

func (p *Parser) forClause(s *Stmt) {
	fc := &ForClause{ForPos: p.pos}
	p.next()
	fc.Loop = p.loop(fc.ForPos)

	start, end := "do", "done"
	if pos, ok := p.gotRsrv("{"); ok {
		p.checkLang(pos, langBashLike|LangMirBSDKorn, "for loops with braces")
		fc.DoPos = pos
		fc.Braces = true
		start, end = "{", "}"
	} else {
		fc.DoPos = p.followRsrv(fc.ForPos, "for foo [in words]", start)
	}

	s.Comments = append(s.Comments, p.accComs...)
	p.accComs = nil
	fc.Do, fc.DoLast = p.followStmts(start, fc.DoPos, end)
	fc.DonePos = p.stmtEnd(fc, "for", end)
	s.Cmd = fc
}

func (p *Parser) loop(fpos Pos) Loop {
	switch p.tok {
	case leftParen, dblLeftParen:
		p.checkLang(p.pos, langBashLike|LangZsh, "c-style fors")
	}
	if p.tok == dblLeftParen {
		cl := &CStyleLoop{Lparen: p.pos}
		old := p.preNested(arithmExprCmd)
		p.next()
		cl.Init = p.arithmExpr(false)
		if !p.got(dblSemicolon) {
			p.follow(p.pos, "expr", semicolon)
			cl.Cond = p.arithmExpr(false)
			p.follow(p.pos, "expr", semicolon)
		}
		cl.Post = p.arithmExpr(false)
		cl.Rparen, _ = p.arithmEnd(dblLeftParen, cl.Lparen, old)
		p.got(semicolon)
		p.got(_Newl)
		return cl
	}
	return p.wordIter("for", fpos)
}

func (p *Parser) wordIter(ftok string, fpos Pos) *WordIter {
	wi := &WordIter{}
	if wi.Name = p.getLit(); wi.Name == nil {
		p.followErr(fpos, ftok, noQuote("a literal"))
	}
	if p.got(semicolon) {
		p.got(_Newl)
		return wi
	}
	p.got(_Newl)
	if pos, ok := p.gotRsrv("in"); ok {
		wi.InPos = pos
		for !p.stopToken() {
			if w := p.getWord(); w == nil {
				p.curErr("word list can only contain words")
			} else {
				wi.Items = append(wi.Items, w)
			}
		}
		p.got(semicolon)
		p.got(_Newl)
	} else if p.tok == _LitWord && p.val == "do" {
	} else {
		p.followErr(fpos, ftok+" foo", noQuote("`in`, `do`, `;`, or a newline"))
	}
	return wi
}

func (p *Parser) selectClause(s *Stmt) {
	fc := &ForClause{ForPos: p.pos, Select: true}
	p.next()
	fc.Loop = p.wordIter("select", fc.ForPos)
	fc.DoPos = p.followRsrv(fc.ForPos, "select foo [in words]", "do")
	fc.Do, fc.DoLast = p.followStmts("do", fc.DoPos, "done")
	fc.DonePos = p.stmtEnd(fc, "select", "done")
	s.Cmd = fc
}

func (p *Parser) caseClause(s *Stmt) {
	cc := &CaseClause{Case: p.pos}
	p.next()
	cc.Word = p.getWord()
	if cc.Word == nil {
		p.followErr(cc.Case, "case", noQuote("a word"))
	}
	end := "esac"
	p.got(_Newl)
	if pos, ok := p.gotRsrv("{"); ok {
		cc.In = pos
		cc.Braces = true
		p.checkLang(cc.Pos(), LangMirBSDKorn, "`case i {`")
		end = "}"
	} else {
		cc.In = p.followRsrv(cc.Case, "case x", "in")
	}
	cc.Items = p.caseItems(end)
	cc.Last, p.accComs = p.accComs, nil
	cc.Esac = p.stmtEnd(cc, "case", end)
	s.Cmd = cc
}

func (p *Parser) caseItems(stop string) (items []*CaseItem) {
	p.got(_Newl)
	for p.tok != _EOF && (p.tok != _LitWord || p.val != stop) {
		ci := &CaseItem{}
		ci.Comments, p.accComs = p.accComs, nil
		p.got(leftParen)
		for p.tok != _EOF {
			if w := p.getWord(); w == nil {
				p.curErr("case patterns must consist of words")
			} else {
				ci.Patterns = append(ci.Patterns, w)
			}
			if p.tok == rightParen {
				break
			}
			if !p.got(or) {
				p.curErr("case patterns must be separated with %#q", or)
			}
		}
		old := p.preNested(switchCase)
		p.next()
		ci.Stmts, ci.Last = p.stmtList(stop)
		p.postNested(old)
		switch p.tok {
		case dblSemicolon, semiAnd, dblSemiAnd, semiOr:
		default:
			ci.Op = Break
			items = append(items, ci)
			return items
		}
		ci.Last = append(ci.Last, p.accComs...)
		p.accComs = nil
		ci.OpPos = p.pos
		ci.Op = CaseOperator(p.tok)
		p.next()
		p.got(_Newl)

		// Split the comments:
		//
		// case x in
		// a)
		//   foo
		//   ;;
		//   # comment for a
		// # comment for b
		// b)
		//   [...]
		split := len(p.accComs)
		for i, c := range slices.Backward(p.accComs) {
			if c.Pos().Col() != p.pos.Col() {
				break
			}
			split = i
		}
		ci.Comments = append(ci.Comments, p.accComs[:split]...)
		p.accComs = p.accComs[split:]

		items = append(items, ci)
	}
	return items
}

func (p *Parser) testClause(s *Stmt) {
	tc := &TestClause{Left: p.pos}
	old := p.preNested(testExpr)
	p.next()
	if tc.X = p.testExprBinary(false); tc.X == nil {
		p.followErrExp(tc.Left, dblLeftBrack)
	}
	tc.Right = p.pos
	if _, ok := p.gotRsrv("]]"); !ok {
		p.matchingErr(tc.Left, dblLeftBrack, dblRightBrack)
	}
	p.postNested(old)
	s.Cmd = tc
}

func (p *Parser) testExprBinary(pastAndOr bool) TestExpr {
	p.got(_Newl)
	if !pastAndOr {
		p.enterNode()
		defer p.leaveNode()
	}
	var left TestExpr
	if pastAndOr {
		left = p.testExprUnary()
	} else {
		left = p.testExprBinary(true)
	}
	if left == nil {
		return left
	}
	p.got(_Newl)
	switch p.tok {
	case andAnd, orOr:
	case _LitWord:
		if p.val == "]]" {
			return left
		}
		if p.tok = token(testBinaryOp(p.val)); p.tok == illegalTok {
			p.curErr("not a valid test operator: %#q", p.val)
		}
	case rdrIn, rdrOut:
	case _EOF, rightParen:
		return left
	case _Lit:
		p.curErr("test operator words must consist of a single literal")
	default:
		p.curErr("not a valid test operator: %#q", p.tok)
	}
	b := &BinaryTest{
		OpPos: p.pos,
		Op:    BinTestOperator(p.tok),
		X:     left,
	}
	switch b.Op {
	case AndTest, OrTest:
		p.next()
		if b.Y = p.testExprBinary(false); b.Y == nil {
			p.followErrExp(b.OpPos, b.Op)
		}
	case TsReMatch:
		p.checkLang(p.pos, langBashLike|LangZsh, "regex tests")
		p.rxOpenParens = 0
		p.rxFirstPart = true
		// TODO(mvdan): Using nested states within a regex will break in
		// all sorts of ways. The better fix is likely to use a stop
		// token, like we do with heredocs.
		p.quote = testExprRegexp
		fallthrough
	default:
		if _, ok := b.X.(*Word); !ok {
			p.posErr(b.OpPos, "expected %#q, %#q or %#q after complex expr",
				AndTest, OrTest, dblRightBrack)
		}
		p.next()
		b.Y = p.followWordTok(token(b.Op), b.OpPos)
	}
	return b
}

func (p *Parser) testExprUnary() TestExpr {
	switch p.tok {
	case _EOF, rightParen:
		return nil
	case _LitWord:
		op := token(testUnaryOp(p.val))
		switch op {
		case illegalTok:
		case tsRefVar, tsModif: // not available in mksh
			if p.lang.in(langBashLike) {
				p.tok = op
			}
		default:
			p.tok = op
		}
	}
	switch p.tok {
	case exclMark:
		u := &UnaryTest{OpPos: p.pos, Op: TsNot}
		p.next()
		if u.X = p.testExprBinary(false); u.X == nil {
			p.followErrExp(u.OpPos, u.Op)
		}
		return u
	case tsExists, tsRegFile, tsDirect, tsCharSp, tsBlckSp, tsNmPipe,
		tsSocket, tsSmbLink, tsSticky, tsGIDSet, tsUIDSet, tsGrpOwn,
		tsUsrOwn, tsModif, tsRead, tsWrite, tsExec, tsNoEmpty,
		tsFdTerm, tsEmpStr, tsNempStr, tsOptSet, tsVarSet, tsRefVar:
		u := &UnaryTest{OpPos: p.pos, Op: UnTestOperator(p.tok)}
		p.next()
		u.X = p.followWordTok(token(u.Op), u.OpPos)
		return u
	case leftParen:
		pe := &ParenTest{Lparen: p.pos}
		p.next()
		if pe.X = p.testExprBinary(false); pe.X == nil {
			p.followErrExp(pe.Lparen, leftParen)
		}
		pe.Rparen = p.matched(pe.Lparen, leftParen, rightParen)
		return pe
	case _LitWord:
		if p.val == "]]" {
			return nil
		}
		fallthrough
	default:
		if w := p.getWord(); w != nil {
			return w
		}
		// otherwise we'd return a typed nil above
		return nil
	}
}

func (p *Parser) declClause(s *Stmt) {
	ds := &DeclClause{Variant: p.lit(p.pos, p.val)}
	p.next()
	for !p.stopToken() && !p.peekRedir() {
		if p.hasValidIdent() {
			ds.Args = append(ds.Args, p.getAssign(false))
		} else if p.tok.isLit() && p.eqlOffs > 0 && !strings.Contains(p.val[:p.eqlOffs], "{") {
			p.curErr("invalid var name")
		} else if p.tok == _LitWord && ValidName(p.val) {
			ds.Args = append(ds.Args, &Assign{
				Naked: true,
				Name:  p.getLit(),
			})
		} else if w := p.getWord(); w != nil {
			ds.Args = append(ds.Args, &Assign{
				Naked: true,
				Value: w,
			})
		} else {
			p.followErr(p.pos, ds.Variant.Value, noQuote("names or assignments"))
		}
	}
	s.Cmd = ds
}

func isBashCompoundCommand(tok token, val string) bool {
	switch tok {
	case leftParen, dblLeftParen:
		return true
	case _LitWord:
		switch val {
		case "{", "if", "while", "until", "for", "case", "[[",
			"coproc", "let", "function", "declare", "local",
			"export", "readonly", "typeset", "nameref":
			return true
		}
	}
	return false
}

func (p *Parser) timeClause(s *Stmt) {
	tc := &TimeClause{Time: p.pos}
	p.next()
	if _, ok := p.gotRsrv("-p"); ok {
		tc.PosixFormat = true
	}
	p.enterNode()
	tc.Stmt = p.gotStmtPipe(&Stmt{Position: p.pos}, false)
	p.leaveNode()
	s.Cmd = tc
}

func (p *Parser) coprocClause(s *Stmt) {
	cc := &CoprocClause{Coproc: p.pos}
	p.enterNode()
	defer p.leaveNode()
	if p.next(); isBashCompoundCommand(p.tok, p.val) {
		// has no name
		cc.Stmt = p.gotStmtPipe(&Stmt{Position: p.pos}, false)
		s.Cmd = cc
		return
	}
	cc.Name = p.getWord()
	cc.Stmt = p.gotStmtPipe(&Stmt{Position: p.pos}, false)
	if cc.Stmt == nil {
		if cc.Name == nil {
			p.posErr(cc.Coproc, "coproc clause requires a command")
			return
		}
		// name was in fact the stmt
		cc.Stmt = &Stmt{Position: cc.Name.Pos()}
		cc.Stmt.Cmd = p.call(cc.Name)
		cc.Name = nil
	} else if cc.Name != nil {
		if call, ok := cc.Stmt.Cmd.(*CallExpr); ok {
			// name was in fact the start of a call
			call.Args = append([]*Word{cc.Name}, call.Args...)
			cc.Name = nil
		}
	}
	s.Cmd = cc
}

func (p *Parser) letClause(s *Stmt) {
	lc := &LetClause{Let: p.pos}
	old := p.preNested(arithmExprLet)
	p.next()
	for !p.stopToken() && !p.peekRedir() {
		x := p.arithmExpr(true)
		if x == nil {
			break
		}
		lc.Exprs = append(lc.Exprs, x)
	}
	if len(lc.Exprs) == 0 {
		p.followErrExp(lc.Let, "let")
	}
	p.postNested(old)
	s.Cmd = lc
}

func (p *Parser) bashFuncDecl(s *Stmt) {
	fpos := p.pos
	p.next()
	names := make([]*Lit, 0, 1)
	firstDollar := -1
	for {
		var name *Lit
		if p.tok == _LitWord && p.val != "{" && (firstDollar < 0 || p.val != "}") {
			name = p.lit(p.pos, p.val)
		} else if p.lang == LangZsh {
			name = p.zshFuncDollarName()
			if firstDollar < 0 && name != nil {
				firstDollar = len(names)
			}
		}
		if name == nil {
			break
		}
		names = append(names, name)
		p.next()
	}
	// A nonempty parenthesized word after a raw dollar remains a word.
	hasParens := (firstDollar < 0 || p.r == ')') && p.got(leftParen)
	var bodyPrefix []*Lit
	if firstDollar >= 0 && p.zshFuncHasMoreWordParts(hasParens) {
		// Another word part in the header is outside the trailing-dollar
		// form. Keep the previous parsing of those words as the body.
		bodyPrefix = names[firstDollar:]
		names = names[:firstDollar]
		firstDollar = -1
	}
	switch len(names) {
	case 0:
		if hasParens || (p.tok == _LitWord && p.val == "{") {
			p.checkLang(fpos, LangZsh, "anonymous functions")
		} else if !p.lang.in(LangZsh) {
			p.followErr(fpos, "function", noQuote("a name"))
		}
		names = nil // avoid non-nil zero-length slices
	case 1:
		// allowed in all variants
	default:
		p.checkLang(fpos, LangZsh, "multi-name functions")
	}
	var rawDollarHeaderEnd *Pos
	if firstDollar >= 0 {
		end := names[len(names)-1].End()
		if hasParens && p.tok == rightParen {
			end = posAddCol(p.pos, 1)
		}
		rawDollarHeaderEnd = &end
	}
	if hasParens {
		p.follow(fpos, "function foo(", rightParen)
	}
	p.funcDecl(s, fpos, true, hasParens, rawDollarHeaderEnd, bodyPrefix, names...)
}

func (p *Parser) zshFuncHasMoreWordParts(hasParens bool) bool {
	return !hasParens && !p.stopToken() && !p.peekRedir() && !(p.tok == _LitWord && (p.val == "{" || p.val == "}"))
}

func (p *Parser) zshFuncDollarName() *Lit {
	pos, value := p.pos, ""
	if p.tok == _Lit && p.r == '$' {
		spaced := p.spaced
		value = p.val
		p.next()
		if p.err != nil {
			return nil
		}
		if !p.zshFuncTrailingDollar() {
			p.zshFuncLookahead.pos = p.pos
			p.zshFuncLookahead.tok = p.tok
			p.zshFuncLookahead.r = p.r
			p.tok, p.pos, p.spaced, p.r = _Lit, pos, spaced, '$'
			return nil
		}
	} else if !p.zshFuncTrailingDollar() {
		return nil
	}
	name := p.lit(pos, value+"$")
	name.ValueEnd = posAddCol(p.pos, 1)
	return name
}

func (p *Parser) zshFuncTrailingDollar() bool {
	if p.tok != dollar {
		return false
	}
	switch p.r {
	case ' ', '\t', '\n', '\r', ';', '|', '&', ')', runeEOF:
		return true
	case '(':
		// After multiple continuations the lexer can leave () outside
		// the dollar token, where it acts as the declaration's parentheses.
		return p.peek() == ')'
	case '<':
		return p.peek() != '(' && !p.zshNumRange()
	case '>':
		return p.peek() != '('
	case '`':
		return p.backquoteEnd()
	case '}':
		switch p.peek() {
		case ' ', '\t', '\n', '\r', ';', '&', '|', ')', utf8.RuneSelf:
			return true
		}
	}
	return false
}

func (p *Parser) testDecl(s *Stmt) {
	td := &TestDecl{Position: p.pos}
	p.next()
	if td.Description = p.getWord(); td.Description == nil {
		p.followErr(td.Position, "@test", noQuote("a description word"))
	}
	if td.Body = p.getStmt(false, false, true); td.Body == nil {
		p.followErr(td.Position, `@test "desc"`, noQuote("a statement"))
	}
	s.Cmd = td
}

func (p *Parser) unexpectedInCallExpr(ce *CallExpr) {
	// Note that we'll only keep the first error that happens.
	if len(ce.Args) > 0 {
		if cmd := ce.Args[0].Lit(); isBashCompoundCommand(_LitWord, cmd) {
			p.checkLang(p.pos, langBashLike, "the %#q builtin", cmd)
		}
	}
	p.curErr("a command can only contain words and redirects; encountered %#q", p.tok)
}

func (p *Parser) callExpr(s *Stmt, w *Word, assign bool, prefix ...*Lit) {
	ce := p.call(w)
	if w == nil {
		ce.Args = ce.Args[:0]
	}
	if assign {
		ce.Assigns = append(ce.Assigns, p.getAssign(true))
	}
	for _, name := range prefix {
		ce.Args = append(ce.Args, p.wordOne(name))
	}
loop:
	for {
		switch p.tok {
		case _EOF, _Newl, semicolon, and, or, andAnd, orOr, orAnd, andPipe, andBang,
			dblSemicolon, semiAnd, dblSemiAnd, semiOr:
			break loop
		case _LitWord:
			if len(ce.Args) == 0 && p.hasValidIdent() {
				ce.Assigns = append(ce.Assigns, p.getAssign(true))
				break
			}
			// Avoid failing later with the confusing "} can only be used to close a block".
			if p.val == "{" && w != nil && w.Lit() == "function" {
				p.checkLang(p.pos, langBashLike, `the "function" builtin`)
			}
			// Zsh does not require a semicolon to close a block.
			if p.lang.in(LangZsh) && p.val == "}" {
				break loop
			}
			w := p.wordOne(p.lit(p.pos, p.val))
			p.next()
			if p.lang.in(LangZsh) && !p.spaced {
				w.Parts = append(w.Parts, p.wordParts(nil)...)
			}
			ce.Args = append(ce.Args, w)
		case _Lit:
			if len(ce.Args) == 0 && p.hasValidIdent() {
				ce.Assigns = append(ce.Assigns, p.getAssign(true))
				break
			}
			ce.Args = append(ce.Args, p.wordAnyNumber())
		case bckQuote:
			if p.backquoteEnd() {
				break loop
			}
			fallthrough
		case dollBrace, dollDblParen, dollParen, dollar, cmdIn, assgnParen, cmdOut,
			sglQuote, dollSglQuote, dblQuote, dollDblQuote, dollBrack,
			globQuest, globStar, globPlus, globAt, globExcl:
			ce.Args = append(ce.Args, p.wordAnyNumber())
		case dblLeftParen:
			p.curErr("%#q can only be used to open an arithmetic cmd", p.tok)
		case leftParen:
			if p.lang.in(LangZsh) && p.r != ')' {
				ce.Args = append(ce.Args, p.wordAnyNumber())
				break
			}
			if p.lang == LangZsh && len(ce.Args) > 0 && len(ce.Assigns) == 0 && len(s.Redirs) == 0 {
				if p.zshBareFuncDecl(s, ce.Args) {
					return
				}
				if len(ce.Args) == 1 {
					p.posErr(ce.Args[0].Pos(), "invalid func name")
				}
			}
			p.unexpectedInCallExpr(ce)
		case rightParen:
			if p.quote == subCmd {
				break loop
			}
			p.unexpectedInCallExpr(ce)
		default:
			if p.peekRedir() {
				p.doRedirect(s)
				continue
			}
			p.unexpectedInCallExpr(ce)
		}
	}
	if len(ce.Args) == 0 {
		ce.Args = nil
	} else {
		for _, asgn := range ce.Assigns {
			if asgn.Index != nil || asgn.Array != nil {
				p.posErr(asgn.Pos(), "inline variables cannot be arrays")
			}
		}
	}
	s.Cmd = ce
}

// zshFuncNameValue removes shell quoting from a static Zsh function name.
// Dynamic names require expansion and cannot be represented by a Lit.
func zshFuncNameValue(word *Word) (string, bool) {
	if len(word.Parts) == 0 {
		return "", false
	}
	if zshFuncNameNeedsExpansion(word) {
		return "", false
	}
	if literal := word.Lit(); literal != "" && !strings.ContainsRune(literal, '\\') {
		return literal, true
	}
	var value []byte
	flags := heredocWordFlags{zsh: true}
	for _, part := range word.Parts {
		var err error
		value, _, err = unquotedWordPart(value, part, false, &flags)
		if err != nil {
			return "", false
		}
	}
	return string(value), utf8.Valid(value)
}

func zshFuncNameNeedsExpansion(word *Word) bool {
	openBrace := false
	for i, part := range word.Parts {
		lit, ok := part.(*Lit)
		if !ok {
			continue
		}
		value := lit.Value
		if i == 0 && (strings.HasPrefix(value, "~") || strings.HasPrefix(value, "=") && (len(value) > 1 || len(word.Parts) > 1)) {
			return true
		}
		for j := 0; j < len(value); j++ {
			switch value[j] {
			case '\\':
				j++
			case '*', '?', '[', '<', '(':
				return true
			case '{':
				openBrace = true
			case '}':
				if openBrace {
					return true // Zsh's BRACE_CCL can expand even {abc}.
				}
			}
		}
	}
	return false
}

func (p *Parser) zshBareFuncDecl(s *Stmt, words []*Word) bool {
	names := make([]*Lit, len(words))
	var nameWords []*Word
	for i, word := range words {
		if len(word.Parts) == 0 {
			return false
		}
		for _, part := range word.Parts {
			if _, ok := part.(*ProcSubst); ok {
				// Zsh rejects process substitutions in a function name.
				return false
			}
		}
		value, ok := zshFuncNameValue(word)
		raw := word.Lit()
		if ok {
			names[i] = &Lit{Value: value, ValuePos: word.Pos(), ValueEnd: word.End()}
		}
		if !ok || raw == "" || raw != value {
			if nameWords == nil {
				nameWords = make([]*Word, len(words))
			}
			nameWords[i] = word
		}
	}
	pos := words[0].Pos()
	p.next()
	p.follow(pos, "foo(", rightParen)
	fd := p.funcDecl(s, pos, false, true, nil, nil, names...)
	fd.nameWords = nameWords
	return true
}

func (p *Parser) funcDecl(s *Stmt, pos Pos, long, withParens bool, rawDollarHeaderEnd *Pos, bodyPrefix []*Lit, names ...*Lit) *FuncDecl {
	fd := &FuncDecl{
		Position: pos,
		RsrvWord: long,
		Parens:   withParens,
	}
	if long && p.lang == LangZsh {
		for i, name := range names {
			word := p.wordOne(name)
			value, static := zshFuncNameValue(word)
			if static && value == name.Value {
				continue
			}
			if fd.nameWords == nil {
				fd.nameWords = make([]*Word, len(names))
			}
			fd.nameWords[i] = word
			if static {
				decoded := *name
				decoded.Value = value
				names[i] = &decoded
			} else {
				names[i] = nil
			}
		}
	}
	moreNameParts := long && p.lang == LangZsh && p.zshFuncHasMoreWordParts(withParens)
	if rawDollarHeaderEnd != nil {
		for p.tok == _Newl || p.tok == semicolon {
			p.next()
		}
	} else {
		p.got(_Newl)
	}
	if rawDollarHeaderEnd != nil && p.zshFuncEmptyBody() {
		// Charge the empty body like a regular statement and keep the
		// enclosing token available to its own parser.
		p.enterNode()
		p.leaveNode()
		if p.err == nil {
			fd.Body = &Stmt{Position: *rawDollarHeaderEnd, Comments: p.accComs}
			p.accComs = nil
		}
	} else {
		// TODO: reject any body which isn't a compound command, like a quoted word
		fd.Body = p.getStmt(false, false, true, bodyPrefix...)
	}
	if fd.Body == nil {
		p.followErr(fd.Pos(), "foo()", noQuote("a statement"))
	} else if moreNameParts {
		if nested, ok := fd.Body.Cmd.(*FuncDecl); ok && !nested.RsrvWord && len(fd.Body.Redirs) == 0 {
			// The fallback recognized a bare declaration on the same
			// logical line. Its names belong to this header.
			if nested.nameWords != nil {
				if fd.nameWords == nil {
					fd.nameWords = make([]*Word, len(names))
				}
				fd.nameWords = append(fd.nameWords, nested.nameWords...)
			}
			if nested.Name != nil {
				names = append(names, nested.Name)
			} else {
				names = append(names, nested.Names...)
			}
			fd.Parens, fd.Body = nested.Parens, nested.Body
		}
	}
	if len(names) == 1 && names[0] != nil {
		fd.Name = names[0]
	} else {
		fd.Names = names
	}
	s.Cmd = fd
	return fd
}

func (p *Parser) zshFuncEmptyBody() bool {
	switch p.tok {
	case _EOF, andAnd, orOr, or, orAnd, rightParen, dblSemicolon, semiAnd, dblSemiAnd, semiOr:
		return true
	case _LitWord:
		return p.val == "}"
	case bckQuote:
		return p.backquoteEnd()
	}
	return false
}

// ParseDepthError is a binding resource refusal, not a shell grammar diagnostic.
// It carries no source position or partial tree and is distinct from ParseError.
type ParseDepthError struct {
	// MaxDepth is the configured binding policy in native node-nesting units.
	MaxDepth int
	// Depth is the rejected work count, not a number of runtime stack frames.
	Depth int
}

// Error describes resource accounting without presenting it as invalid grammar.
func (e ParseDepthError) Error() string {
	return fmt.Sprintf("parse resource limit: native node nesting work (%d units) exceeds %d", e.Depth, e.MaxDepth)
}

// ParseNestingLimit selects a binding node-nesting budget without changing shell
// grammar. Zero retains the official default; configuration survives parser reuse.
// A unit is one level of parser recursion into a statement, word, or expression.
// The operators of a flat "&&" / "||" list, a "|" / "|&" pipeline, or a
// left-associative arithmetic chain cost no units, so such a chain costs as
// much as its most deeply nested element.
// Negative limits panic, like other invalid parser options. The typed resource
// failure uses ordinary terminal error propagation in every parser entrypoint;
// Parse additionally omits its partial File when returning that failure.
func ParseNestingLimit(limit int) ParserOption {
	if limit < 0 {
		panic("negative parse nesting limit")
	}
	return func(p *Parser) { p.parseDepthLimit = limit }
}
