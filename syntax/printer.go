// Copyright (c) 2016, Daniel Martí <mvdan@mvdan.cc>
// See LICENSE for licensing information

package syntax

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"unicode"
	"unicode/utf8"

	"mvdan.cc/sh/v3/fileutil"
	"mvdan.cc/sh/v3/internal"
)

// PrinterOption is a function which can be passed to NewPrinter
// to alter its behavior. To apply option to existing Printer
// call it directly, for example KeepPadding(true)(printer).
type PrinterOption func(*Printer)

// printerVariant sets the shell language used to format heredocs.
// By default, or with [LangAuto], the printer selects a compatible variant
// to read back each delimiter.
func printerVariant(lang LangVariant) PrinterOption {
	if lang != LangAuto {
		lang = lang.parserVariant()
	}
	return func(p *Printer) { p.lang = lang }
}

func init() {
	internal.SetPrinterVariant = func(printer any, variant int) {
		printerVariant(LangVariant(variant))(printer.(*Printer))
	}
}

// Indent sets the number of spaces used for indentation. If set to 0,
// tabs will be used instead.
func Indent(spaces uint) PrinterOption {
	return func(p *Printer) { p.indentSpaces = spaces }
}

// BinaryNextLine will make binary operators appear on the next line
// when a binary command, such as a pipe, spans multiple lines. A
// backslash will be used.
func BinaryNextLine(enabled bool) PrinterOption {
	return func(p *Printer) { p.binNextLine = enabled }
}

// SwitchCaseIndent will make switch cases be indented. As such, switch
// case bodies will be two levels deeper than the switch itself.
func SwitchCaseIndent(enabled bool) PrinterOption {
	return func(p *Printer) { p.swtCaseIndent = enabled }
}

// TODO(v4): consider turning this into a "space all operators" option, to also
// allow foo=( bar baz ), (( x + y )), and so on.

// SpaceRedirects will put a space after most redirection operators. The
// exceptions are '>&', '<&', '>(', and '<('.
func SpaceRedirects(enabled bool) PrinterOption {
	return func(p *Printer) { p.spaceRedirects = enabled }
}

// KeepPadding will keep most nodes and tokens in the same column that
// they were in the original source. This allows the user to decide how
// to align and pad their code with spaces.
//
// Note that this feature is best-effort and will only keep the
// alignment stable, so it may need some human help the first time it is
// run.
//
// Deprecated: this formatting option is flawed and buggy, and often does
// not result in what the user wants when the code gets complex enough.
// The next major version, v4, will remove this feature entirely.
// See: https://github.com/mvdan/sh/issues/658
func KeepPadding(enabled bool) PrinterOption {
	return func(p *Printer) {
		if enabled && !p.keepPadding {
			// Enable the flag, and set up the writer wrapper.
			p.keepPadding = true
			p.cols.Writer = p.w.(*bufio.Writer)
			p.w = &p.cols

		} else if !enabled && p.keepPadding {
			// Ensure we reset the state to that of NewPrinter.
			p.keepPadding = false
			p.w = p.cols.Writer
			p.cols = colCounter{}
		}
	}
}

// Minify will print programs in a way to save the most bytes possible.
// For example, indentation and comments are skipped, and extra
// whitespace is avoided when possible.
func Minify(enabled bool) PrinterOption {
	return func(p *Printer) { p.minify = enabled }
}

// SingleLine will attempt to print programs in one line. For example, lists of
// commands or nested blocks do not use newlines in this mode. Note that some
// newlines must still appear, such as those following comments or around
// here-documents.
//
// Print's trailing newline when given a [*File] is not affected by this option.
func SingleLine(enabled bool) PrinterOption {
	return func(p *Printer) { p.singleLine = enabled }
}

// FunctionNextLine will place a function's opening braces on the next line.
func FunctionNextLine(enabled bool) PrinterOption {
	return func(p *Printer) { p.funcNextLine = enabled }
}

// NewPrinter allocates a new Printer and applies any number of options.
func NewPrinter(opts ...PrinterOption) *Printer {
	p := &Printer{
		w:         bufio.NewWriter(nil),
		tabWriter: new(tabwriter.Writer),
		lang:      LangAuto,
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// Print "pretty-prints" the given syntax tree node to the given writer. Writes
// to w are buffered.
//
// The node types supported at the moment are [*File], [*Stmt], [*Word], [*Assign], any
// [Command] node, and any WordPart node. A trailing newline will only be printed
// when a [*File] is used, except when the source ends inside a heredoc body.
func (p *Printer) Print(w io.Writer, node Node) error {
	p.reset()

	if p.minify && p.singleLine {
		return fmt.Errorf("Minify and SingleLine together are not supported yet; please file an issue describing your use case: https://github.com/mvdan/sh/issues")
	}

	// TODO: consider adding a raw mode to skip the tab writer, much like in
	// go/printer.
	twmode := tabwriter.DiscardEmptyColumns | tabwriter.StripEscape
	tabwidth := 8
	if p.indentSpaces == 0 {
		// indenting with tabs
		twmode |= tabwriter.TabIndent
	} else {
		// indenting with spaces
		tabwidth = int(p.indentSpaces)
	}
	p.tabWriter.Init(w, 0, tabwidth, 1, ' ', twmode)
	w = p.tabWriter

	p.w.Reset(w)
	switch node := node.(type) {
	case *File:
		p.stmtList(node.Stmts, node.Last)
		p.newline(Pos{}, true)
	case *Stmt:
		p.stmtList([]*Stmt{node}, nil)
	case Command:
		p.command(node, nil)
	case *Word:
		p.line = node.Pos().Line()
		p.word(node)
	case WordPart:
		p.line = node.Pos().Line()
		p.wordPart(node, nil)
	case *Assign:
		p.line = node.Pos().Line()
		p.assigns([]*Assign{node})
	default:
		return fmt.Errorf("unsupported node type: %T", node)
	}
	_, isFile := node.(*File)
	p.flushHeredocs(!isFile)
	p.flushComments()
	if p.err != nil {
		return p.err
	}

	// flush the writers
	if err := p.w.Flush(); err != nil {
		return err
	}
	if tw, _ := w.(*tabwriter.Writer); tw != nil {
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	return nil
}

type bufWriter interface {
	Write([]byte) (int, error)
	WriteString(string) (int, error)
	WriteByte(byte) error
	Reset(io.Writer)
	Flush() error
}

type heredocWordWriter struct {
	*bufio.Writer
	collapseContinuations bool
}

type pendingHeredoc struct {
	redirect *Redirect
	stop     string
	quoted   bool
	partial  bool
}

type colCounter struct {
	*bufio.Writer
	column    int
	lineStart bool
}

func (c *colCounter) addByte(b byte) {
	switch b {
	case '\n':
		c.column = 0
		c.lineStart = true
	case '\t', ' ', tabwriter.Escape:
	default:
		c.lineStart = false
	}
	c.column++
}

func (c *colCounter) WriteByte(b byte) error {
	c.addByte(b)
	return c.Writer.WriteByte(b)
}

func (c *colCounter) Write(b []byte) (int, error) {
	for _, x := range b {
		c.addByte(x)
	}
	return c.Writer.Write(b)
}

func (c *colCounter) WriteString(s string) (int, error) {
	for _, b := range []byte(s) {
		c.addByte(b)
	}
	return c.Writer.WriteString(s)
}

func (c *colCounter) Reset(w io.Writer) {
	c.column = 1
	c.lineStart = true
	c.Writer.Reset(w)
}

// Printer holds the internal state of the printing mechanism of a
// program.
type Printer struct {
	w         bufWriter
	tabWriter *tabwriter.Writer
	cols      colCounter // used for [KeepPadding]

	lang           LangVariant
	indentSpaces   uint
	binNextLine    bool
	swtCaseIndent  bool
	spaceRedirects bool
	keepPadding    bool
	minify         bool
	singleLine     bool
	funcNextLine   bool

	wantSpace wantSpaceState // whether space is required or has been written

	wantNewline bool // newline is wanted for pretty-printing; ignored by singleLine; ignored by singleLine
	mustNewline bool // newline is required to keep shell syntax valid
	wroteSemi   bool // wrote ';' for the current statement

	// pendingComments are any comments in the current line or statement
	// that we have yet to print. This is useful because that way, we can
	// ensure that all comments are written immediately before a newline.
	// Otherwise, in some edge cases we might wrongly place words after a
	// comment in the same line, breaking programs.
	pendingComments []Comment

	// firstLine means we are still writing the first line
	firstLine bool
	// line is the current line number
	line uint

	// lastLevel is the last level of indentation that was used.
	lastLevel uint
	// level is the current level of indentation.
	level uint
	// levelIncs records which indentation level increments actually
	// took place, to revert them once their section ends.
	levelIncs []bool

	nestedBinary    bool
	zshParam        bool
	zshSubscript    bool
	keepParamBraces bool

	// pendingHdocs is the list of pending heredocs to write.
	pendingHdocs    []pendingHeredoc
	delimiterParser *Parser
	err             error

	// used when printing <<- heredocs with tab indentation
	tabsPrinter *Printer
}

func (p *Printer) reset() {
	p.wantSpace = spaceWritten
	p.wantNewline, p.mustNewline = false, false
	p.pendingComments = p.pendingComments[:0]

	// minification uses its own newline logic
	p.firstLine = !p.minify
	p.line = 0

	p.lastLevel, p.level = 0, 0
	p.levelIncs = p.levelIncs[:0]
	p.nestedBinary = false
	p.zshParam = false
	p.zshSubscript = false
	p.pendingHdocs = p.pendingHdocs[:0]
	p.err = nil
}

func (p *Printer) spaces(n uint) {
	for range n {
		p.w.WriteByte(' ')
	}
}

func (p *Printer) space() {
	p.w.WriteByte(' ')
	p.wantSpace = spaceWritten
}

func (p *Printer) spacePad(pos Pos) {
	if p.cols.lineStart && p.indentSpaces == 0 {
		// Never add padding at the start of a line unless we are indenting
		// with spaces, since this may result in mixing of spaces and tabs.
		return
	}
	if p.wantSpace == spaceRequired {
		p.w.WriteByte(' ')
		p.wantSpace = spaceWritten
	}
	for p.keepPadding && p.cols.column > 0 && p.cols.column < int(pos.Col()) {
		p.w.WriteByte(' ')
	}
}

// wantsNewline reports whether we want to print at least one newline before
// printing a node at a given position. A zero position can be given to simply
// tell if we want a newline following what's just been printed.
func (p *Printer) wantsNewline(pos Pos, escapingNewline bool) bool {
	if p.mustNewline {
		// We must have a newline here.
		return true
	}
	if p.singleLine && len(p.pendingComments) == 0 {
		if !escapingNewline && len(p.pendingHdocs) > 0 {
			// Keep a queued heredoc before the next statement or closer
			// if its body precedes that token in the source.
			r := p.pendingHdocs[len(p.pendingHdocs)-1].redirect
			close := r.CloseEnd
			if !close.IsValid() {
				close = r.ClosePos
			}
			if close.IsValid() && pos.Line() > close.Line() {
				return true
			}
		}
		// The newline is optional, and singleLine skips it.
		// Don't skip if there are any pending comments,
		// as that might move them further down to the wrong place.
		return false
	}
	if escapingNewline && p.minify {
		return false
	}
	// The newline is optional, and we want it via either wantNewline or via
	// the position's line.
	return p.wantNewline || pos.Line() > p.line
}

func (p *Printer) bslashNewl() {
	if p.wantSpace == spaceRequired {
		p.space()
	}
	p.w.WriteString("\\\n")
	p.line++
	p.indent()
}

func (p *Printer) spacedString(s string, pos Pos) {
	p.spacePad(pos)
	p.w.WriteString(s)
	p.wantSpace = spaceRequired
}

func (p *Printer) spacedToken(s string, pos Pos) {
	if p.minify {
		p.w.WriteString(s)
		p.wantSpace = spaceNotRequired
		return
	}
	p.spacePad(pos)
	p.w.WriteString(s)
	p.wantSpace = spaceRequired
}

func (p *Printer) semiOrNewl(s string, pos Pos) {
	if p.wantsNewline(Pos{}, false) || len(p.pendingHdocs) > 0 {
		p.newline(pos, false)
		p.indent()
	} else {
		if !p.wroteSemi {
			p.w.WriteByte(';')
		}
		if !p.minify {
			p.space()
		}
		p.advanceLine(pos.Line())
	}
	p.w.WriteString(s)
	p.wantSpace = spaceRequired
}

func (p *Printer) writeLit(s string) {
	escapes := p.w
	if p.w == &p.cols && !p.keepPadding {
		// When padding resumes, these formatting markers occupy no columns.
		escapes = p.cols.Writer
	}
	p.writeLitWithEscapes(s, escapes)
}

func (p *Printer) writeLitWithEscapes(s string, escapes bufWriter) {
	// Nested <<- writers protect data after stripping indentation; other
	// writers must hide literal layout-control bytes from text/tabwriter.
	nested := hasHeredocIndent(p.w)
	_, capture := p.w.(*heredocWordWriter)
	// Preserve the upstream whole-literal escaping for horizontal tabs. For
	// VT/FF alone, protect just those data bytes so physical newlines remain
	// visible to tabwriter's alignment of subsequent lines and comments.
	if !nested && !capture && strings.ContainsAny(s, "\t\v\f") {
		if strings.Contains(s, "\t") {
			escapes.WriteByte(tabwriter.Escape)
			defer escapes.WriteByte(tabwriter.Escape)
		} else {
			for {
				i := strings.IndexAny(s, "\v\f")
				if i < 0 {
					break
				}
				p.w.WriteString(s[:i])
				escapes.WriteByte(tabwriter.Escape)
				p.w.WriteByte(s[i])
				escapes.WriteByte(tabwriter.Escape)
				s = s[i+1:]
			}
		}
	}
	p.w.WriteString(s)
}

// heredocVariant identifies the lexer differences visible in an AST delimiter.
// POSIX treats a dollar sign before a single quote as a literal. Zsh does the
// same before a double quote and accepts unquoted numeric ranges.
func heredocVariant(w *Word) LangVariant {
	lang := LangBash
	literalDollar := false
	for _, part := range w.Parts {
		switch part := part.(type) {
		case *SglQuoted:
			if literalDollar && !part.Dollar {
				return LangPOSIX
			}
		case *DblQuoted:
			if literalDollar && !part.Dollar {
				lang = LangZsh
			}
		case *Lit:
			for i := 0; i < len(part.Value); i++ {
				switch part.Value[i] {
				case '\\':
					i++ // skip an escaped byte
				case '<':
					lang = LangZsh
				}
			}
		}
		lit, ok := part.(*Lit)
		literalDollar = ok && lit.Value == "$"
	}
	return lang
}

// savedHeredocCloser reports whether an older tree recorded a body extending
// through its closer, despite omitting ClosePos.
func savedHeredocCloser(r *Redirect, stop []byte) bool {
	if r.Hdoc == nil {
		return r.OpPos.IsValid()
	}
	if !r.Hdoc.Pos().IsValid() || !r.Hdoc.End().IsValid() {
		return false
	}
	value := r.Hdoc.Lit()
	tail := value[strings.LastIndexByte(value, '\n')+1:]
	if tail != "" && (r.Op != DashHdoc || strings.Trim(tail, "\t") != "") {
		// A saved closer could leave tabs from <<-, but could not leave
		// other body bytes on its line. Source gaps can come from NULs.
		return false
	}
	bodyStart, bodyEnd := r.Hdoc.Pos(), r.Hdoc.End()
	if strings.Contains(value, "\r\n") && bodyStart.Line() > 0 &&
		bodyEnd.Line() == bodyStart.Line()+uint(strings.Count(value, "\n")) {
		// The old parser discarded CRLF before matching. A physical
		// CRLF lookalike in the body is evidence that the newer parser
		// retained a partial body, even if its last line is all tabs.
		lookalike := string(stop) + "\r"
		for line := range strings.SplitSeq(value, "\n") {
			if r.Op == DashHdoc {
				line = strings.TrimLeft(line, "\t")
			}
			if line == lookalike {
				return false
			}
		}
	}
	start, end := bodyStart.Offset(), bodyEnd.Offset()
	return end >= start && end-start >= uint(len(value)+len(stop)) &&
		r.Hdoc.End().Col() > uint(len(stop))
}

func partialHeredoc(r *Redirect, quoted bool, stop []byte) bool {
	if !quoted || r.ClosePos.IsValid() || !r.OpPos.IsValid() {
		return false
	}
	if r.Hdoc == nil || len(r.Hdoc.Parts) == 0 {
		return r.hdocInfo&internal.HeredocPartial != 0
	}
	_, literal := r.Hdoc.Parts[0].(*Lit)
	return len(r.Hdoc.Parts) == 1 && literal && (r.hdocInfo&internal.HeredocPartial != 0 || !savedHeredocCloser(r, stop))
}

func (p *Printer) heredocWord(r *Redirect) error {
	if r.Word == nil || len(r.Word.Parts) == 0 {
		return errors.New("missing heredoc delimiter word")
	}
	// Render only word parts that cannot write other commands or heredocs
	// while the output is being captured.
	valid := true
	Walk(r.Word, func(node Node) bool {
		switch node.(type) {
		case nil, *Word, *Lit, *SglQuoted, *DblQuoted:
			return true
		default:
			valid = false
			return false
		}
	})
	if !valid {
		return errors.New("unsupported word part in heredoc delimiter")
	}

	continued := !p.singleLine && r.Word.Pos().Line() > p.line
	if continued {
		p.bslashNewl()
	}
	var opening strings.Builder
	w := p.w
	nested := hasHeredocIndent(w)
	p.w = &heredocWordWriter{
		Writer:                bufio.NewWriterSize(&opening, 128),
		collapseContinuations: nested,
	}
	p.word(r.Word)
	p.w.Flush()
	p.w = w
	text := opening.String()
	if nested && strings.ContainsRune(text, '\n') {
		return errors.New("cannot reindent a multiline heredoc delimiter inside a tab-stripping heredoc")
	}

	prefix := r.Op.String()
	separate := !continued && !p.spaceRedirects && r.Op == Hdoc && len(text) > 0 && (text[0] == '-' || text[0] == '<')
	if continued || p.spaceRedirects || separate {
		prefix += " "
	}
	if p.delimiterParser == nil {
		p.delimiterParser = NewParser()
	}
	lang := p.lang
	if lang == LangAuto {
		if r.hdocInfo&internal.HeredocZsh != 0 || strings.ContainsRune(text, '\x00') {
			lang = LangZsh
		} else {
			lang = heredocVariant(r.Word)
		}
	}
	Variant(lang)(p.delimiterParser)
	stop, quoted, nonASCIIUnicode, err := p.delimiterParser.parsePrintedHeredocDelimiter(prefix, text, r, p.lang == LangAuto)
	if err != nil {
		return err
	}
	if nonASCIIUnicode && bareHeredocCR(r.Word) {
		return errors.New("carriage return in heredoc delimiter")
	}
	if nonASCIIUnicode && r.OpPos.IsValid() && !r.ClosePos.IsValid() {
		// Bash may already have closed the source heredoc on an escape
		// spelling in another locale. Positionless ASTs can generate one.
		return errors.New("unclosed heredoc with a non-ASCII Unicode escape")
	}
	if separate {
		p.space()
	}
	p.writeLit(text)
	p.wantSpace = spaceRequired
	legacyStop := stop
	if quoted && !r.ClosePos.IsValid() && r.hdocInfo&internal.HeredocPartial == 0 {
		legacyStop = legacyHeredocDelimiter(r.Word)
	}
	partial := partialHeredoc(r, quoted, legacyStop)
	if !partial && !r.ClosePos.IsValid() && savedHeredocCloser(r, legacyStop) {
		stop = legacyStop
	}
	p.pendingHdocs = append(p.pendingHdocs, pendingHeredoc{r, string(stop), quoted, partial})
	return nil
}

func (p *Printer) incLevel() {
	inc := false
	if p.level <= p.lastLevel || len(p.levelIncs) == 0 {
		p.level++
		inc = true
	} else if last := &p.levelIncs[len(p.levelIncs)-1]; *last {
		*last = false
		inc = true
	}
	p.levelIncs = append(p.levelIncs, inc)
}

func (p *Printer) decLevel() {
	if p.levelIncs[len(p.levelIncs)-1] {
		p.level--
	}
	p.levelIncs = p.levelIncs[:len(p.levelIncs)-1]
}

func (p *Printer) indent() {
	if p.minify {
		return
	}
	p.lastLevel = p.level
	switch {
	case p.level == 0:
	case p.indentSpaces == 0:
		p.w.WriteByte(tabwriter.Escape)
		for i := uint(0); i < p.level; i++ {
			p.w.WriteByte('\t')
		}
		p.w.WriteByte(tabwriter.Escape)
	default:
		p.spaces(p.indentSpaces * p.level)
	}
}

// TODO(mvdan): add an indent call at the end of newline?

// newline prints one newline and advances p.line to pos.Line().
func (p *Printer) newline(pos Pos, atEOF bool) {
	if p.flushHeredocs(atEOF) {
		return
	}
	p.flushComments()
	p.w.WriteByte('\n')
	p.wantSpace = spaceWritten
	p.wantNewline, p.mustNewline = false, false
	p.advanceLine(pos.Line())
}

func (p *Printer) advanceLine(line uint) {
	p.line = max(p.line, line)
}

// flushHeredocs writes the pending bodies. At EOF, it reports whether it
// preserved a final body with no closing line or trailing newline.
func (p *Printer) flushHeredocs(atEOF bool) bool {
	if len(p.pendingHdocs) == 0 {
		return false
	}
	hdocs := p.pendingHdocs
	p.pendingHdocs = p.pendingHdocs[:0]
	coms := p.pendingComments
	p.pendingComments = nil
	if len(coms) > 0 {
		c := coms[0]
		if c.Pos().Line() == p.line {
			p.pendingComments = append(p.pendingComments, c)
			p.flushComments()
			coms = coms[1:]
		}
	}

	// Reuse the last indentation level, as
	// indentation levels are usually changed before
	// newlines are printed along with their
	// subsequent indentation characters.
	newLevel := p.level
	p.level = p.lastLevel

	keptEOF := false
	for i, doc := range hdocs {
		r := doc.redirect
		p.line++
		p.w.WriteByte('\n')
		p.wantSpace = spaceWritten
		p.wantNewline, p.mustNewline = false, false
		if atEOF && i == len(hdocs)-1 && doc.partial {
			restoreIndent := withoutHeredocIndent(&p.w)
			if r.Hdoc != nil {
				p.writeLit(r.Hdoc.Lit())
			}
			if restoreIndent != nil {
				// Even on its own line, the closing backquote is still
				// immediately after the body, where tabs would be data.
				restoreIndent(true)
			}
			keptEOF = true
			break
		}
		if r.Op == DashHdoc && p.indentSpaces == 0 && !p.minify {
			if r.Hdoc != nil {
				// Only unquoted delimiters join physical lines; following tabs are data.
				extra := extraIndenter{
					bufWriter:            p.w,
					baseIndent:           int(p.level + 1),
					firstIndent:          -1,
					joinLines:            !doc.quoted,
					keepBareContinuation: p.lang.in(LangPOSIX|LangZsh) || p.lang == LangAuto,
				}
				p.tabsPrinter = &Printer{
					w:            &extra,
					zshSubscript: p.zshSubscript,

					// The options need to persist.
					indentSpaces:   p.indentSpaces,
					binNextLine:    p.binNextLine,
					swtCaseIndent:  p.swtCaseIndent,
					spaceRedirects: p.spaceRedirects,
					keepPadding:    p.keepPadding,
					minify:         p.minify,
					funcNextLine:   p.funcNextLine,
					lang:           p.lang,

					line: r.Hdoc.Pos().Line(),
				}
				p.tabsPrinter.hdocBody(r, doc.quoted)
				if p.err == nil {
					p.err = p.tabsPrinter.err
				}
			}
			p.indent()
			p.writeLit(doc.stop)
		} else {
			// A plain heredoc nested in <<- keeps its own indentation.
			restoreIndent := withoutHeredocIndent(&p.w)
			if r.Hdoc != nil {
				p.hdocBody(r, doc.quoted)
			}
			p.writeLit(doc.stop)
			if restoreIndent != nil {
				restoreIndent(false)
			}
		}
		if r.Hdoc != nil {
			p.advanceLine(r.Hdoc.End().Line())
		}
		p.wantSpace = spaceNotRequired
	}
	p.level = newLevel
	p.pendingComments = coms
	p.mustNewline = true
	return keptEOF
}

// hdocBody prints a heredoc's body, ending it with a newline if it lacks one,
// as the parser ends a heredoc at EOF or a closing backquote.
func (p *Printer) hdocBody(r *Redirect, quoted bool) {
	parts := r.Hdoc.Parts
	if len(parts) == 0 {
		return
	}
	lit, isLit := parts[0].(*Lit)
	if quoted && isLit && len(parts) == 1 {
		// Backslashes are literal here, so print the body as-is,
		// as [Printer.wordPart] would escape a trailing backslash.
		p.writeLit(lit.Value)
	} else {
		p.wordParts(parts, true)
	}
	if hdocNeedsNewline(r) {
		p.w.WriteByte('\n')
		p.line++
	}
}

// hdocNeedsNewline reports whether a heredoc's body was cut short
// in the middle of a line, by EOF or by a closing backquote.
func hdocNeedsNewline(r *Redirect) bool {
	if r.Hdoc == nil || len(r.Hdoc.Parts) == 0 || r.ClosePos.IsValid() {
		return false
	}
	lit, ok := r.Hdoc.Parts[len(r.Hdoc.Parts)-1].(*Lit)
	legacyTabs := r.Op == DashHdoc && r.hdocInfo&internal.HeredocPartial == 0
	return !ok || internal.HeredocLiteralNeedsNewline(lit.Value, legacyTabs, lit.Pos().Offset(), lit.End().Offset())
}

// newline prints between zero and two newlines.
// If any newlines are printed, it advances p.line to pos.Line().
func (p *Printer) newlines(pos Pos) {
	if p.firstLine && len(p.pendingComments) == 0 {
		p.firstLine = false
		return // no empty lines at the top
	}
	if !p.wantsNewline(pos, false) {
		return
	}
	p.flushHeredocs(false)
	p.flushComments()
	p.w.WriteByte('\n')
	p.wantSpace = spaceWritten
	p.wantNewline, p.mustNewline = false, false

	l := pos.Line()
	if l > p.line+1 && !p.minify {
		p.w.WriteByte('\n') // preserve single empty lines
	}
	p.advanceLine(l)
	p.indent()
}

func (p *Printer) rightParen(pos Pos) {
	if len(p.pendingHdocs) > 0 || !p.minify {
		p.newlines(pos)
	}
	p.w.WriteByte(')')
	p.wantSpace = spaceRequired
}

// closingParen prints a closing parenthesis at closePos, separating it from a
// preceding closing parenthesis on the same line to mirror the `( (` spacing
// that startsWithLparen adds to the matching opening parenthesis.
func (p *Printer) closingParen(stmts []*Stmt, last []Comment, openPos, closePos Pos) {
	p.wantSpace = spaceNotRequired
	if len(last) == 0 && len(stmts) == 1 && endsWithRparen(stmts[0]) &&
		(p.singleLine || openPos.Line() == closePos.Line()) {
		p.wantSpace = spaceRequired
	}
	p.spacePad(closePos)
	p.rightParen(closePos)
}

func (p *Printer) semiRsrv(s string, pos Pos) {
	if p.wantsNewline(pos, false) {
		p.newlines(pos)
	} else {
		if !p.wroteSemi {
			p.w.WriteByte(';')
		}
		if !p.minify {
			p.spacePad(pos)
		}
	}
	p.w.WriteString(s)
	p.wantSpace = spaceRequired
}

func (p *Printer) flushComments() {
	if len(p.pendingComments) > 0 {
		// Flush any pending heredocs first. Otherwise, the comments would
		// become part of a heredoc body. flushHeredocs may print and consume
		// an inline comment, so range over pendingComments only after flushing,
		// not over a stale copy that would reprint it after the heredoc.
		p.flushHeredocs(false)
	}
	for i, c := range p.pendingComments {
		p.firstLine = false
		// We can't call any of the newline methods, as they call this
		// function and we'd recurse forever.
		cline := c.Hash.Line()
		switch {
		case p.mustNewline, i > 0, cline > p.line && p.line > 0:
			p.w.WriteByte('\n')
			if cline > p.line+1 {
				p.w.WriteByte('\n')
			}
			p.indent()
			p.wantSpace = spaceWritten
			p.spacePad(c.Pos())
		case p.wantSpace == spaceRequired:
			if p.keepPadding {
				p.spacePad(c.Pos())
			} else {
				p.w.WriteByte('\t')
			}
		case p.wantSpace != spaceWritten:
			p.space()
		}
		// don't go back one line, which may happen in some edge cases
		p.advanceLine(cline)
		p.w.WriteByte('#')
		p.writeLit(trimCommentText(c.Text))
		p.wantNewline = true
		p.mustNewline = true
	}
	p.pendingComments = nil
}

func trimCommentText(s string) string {
	trimmed := strings.TrimRightFunc(s, unicode.IsSpace)
	// Keep whitespace that prevents the comment from ending in a continuation.
	if strings.HasSuffix(trimmed, "\\") && s[len(trimmed):] != "\n" {
		return s
	}
	return trimmed
}

func (p *Printer) comments(comments ...Comment) {
	if p.minify {
		for _, c := range comments {
			if fileutil.Shebang([]byte("#"+c.Text)) != "" && c.Hash.Col() == 1 && c.Hash.Line() == 1 {
				p.w.WriteString("#" + trimCommentText(c.Text))
				p.w.WriteString("\n")
				p.line++
			}
		}
		return
	}
	p.pendingComments = append(p.pendingComments, comments...)
}

func (p *Printer) wordParts(wps []WordPart, quoted bool) {
	// We disallow unquoted escaped newlines between word parts below.
	// However, we want to allow a leading escaped newline for cases such as:
	//
	//   foo <<< \
	//     "bar baz"
	if !quoted && !p.singleLine && wps[0].Pos().Line() > p.line {
		p.bslashNewl()
	}
	for i, wp := range wps {
		var next WordPart
		if i+1 < len(wps) {
			next = wps[i+1]
		}
		if i > 0 && (!p.zshParam || p.zshSubscript) && literalDollarContinuation(wps[i-1], wp) {
			// In Zsh double quotes and subscript patterns, the continuation
			// separates the dollar from an expansion opener.
			p.w.WriteString("\\\n")
			p.advanceLine(wp.Pos().Line())
		}
		// Keep escaped newlines separating word parts when quoted.
		// Note that those escaped newlines don't cause indentaiton.
		// When not quoted, we strip them out consistently,
		// because attempting to keep them would prevent indentation.
		// Can't use p.wantsNewline here, since this is only about
		// escaped newlines.
		for quoted && !p.singleLine && wp.Pos().Line() > p.line {
			p.w.WriteString("\\\n")
			p.line++
		}
		if p.zshSubscript && i > 0 {
			if _, ok := wp.(*ProcSubst); ok {
				// A space would become part of the pattern word.
				p.wantSpace = spaceNotRequired
			}
		}
		p.wordPart(wp, next)
		p.advanceLine(wp.End().Line())
	}
}

func literalDollarContinuation(prev, next WordPart) bool {
	dollar, ok := prev.(*Lit)
	if !ok || dollar.Value != "$" {
		return false
	}
	lit, ok := next.(*Lit)
	return ok && dollar.End().Line() < lit.Pos().Line() &&
		(strings.HasPrefix(lit.Value, "(") || strings.HasPrefix(lit.Value, "["))
}

func (p *Printer) wordPart(wp, next WordPart) {
	switch wp := wp.(type) {
	case *Lit:
		p.writeLit(wp.Value)
		// An odd number of trailing backslashes would escape whatever
		// follows, such as the newline ending a file; escape the last
		// backslash to keep the literal value intact. Parsed source can
		// only hit this case via a lone backslash at the end of a file.
		if n := len(wp.Value) - len(strings.TrimRight(wp.Value, `\`)); n%2 == 1 {
			p.w.WriteByte('\\')
		}
	case *SglQuoted:
		if wp.Dollar {
			p.w.WriteByte('$')
		}
		p.w.WriteByte('\'')
		p.writeLit(wp.Value)
		p.w.WriteByte('\'')
		p.advanceLine(wp.End().Line())
	case *DblQuoted:
		p.dblQuoted(wp)
	case *CmdSubst:
		p.advanceLine(wp.Pos().Line())
		p.cmdSubst(wp)
	case *ParamExp:
		litCont, nameCont := ";", false
		if nextLit, ok := next.(*Lit); ok && nextLit.Value != "" {
			r, size := utf8.DecodeRuneInString(nextLit.Value)
			litCont = nextLit.Value[:size]
			nameCont = zshNameRune(r)
		}
		if p.minify && !p.keepParamBraces && !wp.Short && wp.simple() {
			name := wp.Param.Value
			switch {
			case len(name) > 1 && !ValidName(name): // ${10}
			case ValidName(name + litCont): // ${var}cont
			case nameCont && ValidName(name): // ${var}é, as Zsh would read $varé
			case p.zshSubscript && litCont == "[": // ${var}[ab], not $var[ab]
			default:
				x2 := *wp
				x2.Short = true
				p.paramExp(&x2)
				return
			}
		}
		p.paramExp(wp)
	case *ArithmExp:
		if wp.Bracket && p.lang == LangZsh {
			p.w.WriteString("$[")
			p.arithmExpr(wp.X, false, false)
			p.w.WriteByte(']')
			return
		}
		p.w.WriteString("$((")
		if wp.Unsigned {
			p.w.WriteString("# ")
		}
		p.arithmExpr(wp.X, false, false)
		p.w.WriteString("))")
	case *ExtGlob:
		p.w.WriteString(wp.Op.String())
		p.writeLit(wp.Pattern.Value)
		p.w.WriteByte(')')
	case *ProcSubst:
		// avoid conflict with << and others
		if p.wantSpace == spaceRequired {
			p.space()
		}
		p.w.WriteString(wp.Op.String())
		p.nestedStmts(wp.Stmts, wp.Last, wp.Rparen)
		p.rightParen(wp.Rparen)
	}
}

func (p *Printer) dblQuoted(dq *DblQuoted) {
	if dq.Dollar {
		p.w.WriteByte('$')
	}
	p.w.WriteByte('"')
	capture, _ := p.w.(*heredocWordWriter)
	collapse := capture != nil && capture.collapseContinuations
	if len(dq.Parts) > 0 {
		singleLine := p.singleLine
		p.singleLine = singleLine || collapse
		p.wordParts(dq.Parts, true)
		p.singleLine = singleLine
	}
	// Add any trailing escaped newlines outside heredoc openers.
	for !collapse && p.line < dq.Right.Line() {
		p.w.WriteString("\\\n")
		p.line++
	}
	p.w.WriteByte('"')
}

func (p *Printer) wroteIndex(index ArithmExpr) bool {
	if index == nil {
		return false
	}
	p.w.WriteByte('[')
	// Note that e.g. foo[1,3]=$bar in Zsh does not allow any spaces around the comma,
	// as that breaks the assignment word.
	binary, ok := index.(*BinaryArithm)
	compact := ok && binary.Op == Comma
	p.arithmExpr(index, compact, false)
	p.w.WriteByte(']')
	return true
}

func (p *Printer) paramExp(pe *ParamExp) {
	if pe.nakedIndex() { // arr[x]
		p.writeLit(pe.Param.Value)
		p.wroteIndex(pe.Index)
		return
	}
	oldZshParam := p.zshParam
	p.zshParam = oldZshParam || !pe.Short && p.lang == LangZsh
	p.w.WriteByte('$')
	if !pe.Short {
		p.w.WriteByte('{')
	}
	if pe.Flags != nil {
		p.w.WriteByte('(')
		p.writeLit(pe.Flags.Value)
		p.w.WriteByte(')')
	}
	// Option overrides precede length/existence operators in the Zsh grammar.
	// Reversing these groups changes which parameter and operator are reparsed.
	for _, pre := range [...]struct {
		c     byte
		state OptState
	}{
		{'=', pe.Split},
		{'~', pe.GlobSubst},
		{'^', pe.RcExpand},
	} {
		if pre.state == OptUnset {
			continue
		}
		p.w.WriteByte(pre.c)
		if pre.state == OptOff {
			p.w.WriteByte(pre.c)
		}
	}
	switch {
	case pe.Length:
		p.w.WriteByte('#')
	case pe.Width:
		p.w.WriteByte('%')
	case pe.IsSet:
		p.w.WriteByte('+')
	case pe.Excl:
		p.w.WriteByte('!')
	}
	switch {
	case pe.Param != nil:
		p.writeLit(pe.Param.Value)
	case pe.NestedParam != nil:
		// Note that Zsh supports ${${nested}} but not ${$nested},
		// so we need to avoid that simplification here.
		saved := p.minify
		p.minify = false
		p.wordPart(pe.NestedParam, nil)
		p.minify = saved
	}
	p.wroteIndex(pe.Index)
	switch {
	case len(pe.Modifiers) > 0:
		for _, lit := range pe.Modifiers {
			p.w.WriteByte(':')
			p.w.WriteString(lit.Value)
		}
	case pe.Slice != nil:
		p.w.WriteByte(':')
		if !p.zshParam && pe.Slice.Offset != nil {
			p.advanceLine(pe.Slice.Offset.Pos().Line())
		}
		p.arithmExpr(pe.Slice.Offset, true, true)
		if pe.Slice.Length != nil {
			p.w.WriteByte(':')
			if !p.zshParam {
				p.advanceLine(pe.Slice.Length.Pos().Line())
			}
			p.arithmExpr(pe.Slice.Length, true, false)
		}
	case pe.Repl != nil:
		if pe.Repl.All {
			p.w.WriteByte('/')
		}
		p.w.WriteByte('/')
		p.paramWord(pe.Repl.Orig)
		p.w.WriteByte('/')
		p.paramWord(pe.Repl.With)
	case pe.Names != 0:
		p.writeLit(pe.Names.String())
	case pe.Exp != nil:
		p.w.WriteString(pe.Exp.Op.String())
		p.paramWord(pe.Exp.Word)
	}
	if !pe.Short {
		p.w.WriteByte('}')
	}
	p.zshParam = oldZshParam
}

func (p *Printer) paramWord(w *Word) {
	if w != nil {
		// Keep Zsh's continued operator spelling. Indentation would
		// introduce new bytes into the parameter operand.
		if p.zshParam && !p.singleLine && w.Pos().Line() > p.line {
			p.w.WriteString("\\\n")
		}
		p.advanceLine(w.Pos().Line())
		p.word(w)
	}
}

func hasPartialHeredoc(cs *CmdSubst) bool {
	if len(cs.Stmts) == 0 || !cs.Right.IsValid() {
		return false
	}
	partial := false
	Walk(cs.Stmts[len(cs.Stmts)-1], func(node Node) bool {
		switch n := node.(type) {
		case *CmdSubst, *ProcSubst:
			// Each substitution checks its own heredocs.
			return false
		case *Redirect:
			if n.Word == nil {
				return false
			}
			if n.Hdoc != nil && n.Hdoc.End() == cs.Right && !n.ClosePos.IsValid() {
				partial = partialHeredoc(n, true, legacyHeredocDelimiter(n.Word))
			}
		}
		return !partial
	})
	return partial
}

func (p *Printer) cmdSubst(cs *CmdSubst) {
	partial := cs.Backquotes && hasPartialHeredoc(cs)
	switch {
	case cs.TempFile:
		p.w.WriteString("${")
		p.wantSpace = spaceRequired
		p.nestedStmts(cs.Stmts, cs.Last, cs.Right)
		p.wantSpace = spaceNotRequired
		p.semiRsrv("}", cs.Right)
	case cs.ReplyVar:
		p.w.WriteString("${|")
		p.nestedStmts(cs.Stmts, cs.Last, cs.Right)
		p.wantSpace = spaceNotRequired
		p.semiRsrv("}", cs.Right)
	case cs.Backquotes && (p.zshSubscript || partial):
		p.backquotedSubst(cs, partial)
	// Special case: `# inline comment`
	case cs.Backquotes && len(cs.Stmts) == 0 &&
		len(cs.Last) == 1 && cs.Right.Line() == p.line:
		p.w.WriteString("`#")
		p.w.WriteString(cs.Last[0].Text)
		p.w.WriteString("`")
	default:
		p.w.WriteString("$(")
		if len(cs.Stmts) > 0 && startsWithLparen(cs.Stmts[0]) {
			p.wantSpace = spaceRequired
		} else {
			p.wantSpace = spaceNotRequired
		}
		p.nestedStmts(cs.Stmts, cs.Last, cs.Right)
		// Separate closers that are adjacent in the output. A continued
		// word can make them adjacent even when the source had a line
		// break, and expanding a subshell can do the opposite.
		p.wantSpace = spaceNotRequired
		if len(cs.Last) == 0 && len(cs.Stmts) == 1 && endsWithRparen(cs.Stmts[0]) &&
			len(p.pendingHdocs) == 0 && (p.minify || !p.wantsNewline(cs.Right, false)) {
			p.wantSpace = spaceRequired
		}
		p.spacePad(cs.Right)
		p.rightParen(cs.Right)
	}
}

func (p *Printer) backquotedSubst(cs *CmdSubst, partial bool) {
	p.w.WriteByte('`')
	w := backquoteWriter{bufWriter: p.w}
	p.w = &w
	p.wantSpace = spaceNotRequired
	closing := cs.Right
	if partial {
		// Leave the inline comment queued so the partial flush can emit
		// it at the opener without inserting a synthetic closer.
		closing = Pos{}
	}
	p.nestedStmts(cs.Stmts, cs.Last, closing)
	p.wantSpace = spaceNotRequired
	if partial {
		p.flushHeredocs(true)
	} else {
		p.spacePad(cs.Right)
		if len(p.pendingHdocs) > 0 || !p.minify {
			p.newlines(cs.Right)
		}
	}
	p.w = w.bufWriter
	if w.backslash {
		p.w.WriteString(`\\`)
	}
	p.w.WriteByte('`')
	p.wantSpace = spaceRequired
}

func (p *Printer) loop(loop Loop) {
	switch loop := loop.(type) {
	case *WordIter:
		p.writeLit(loop.Name.Value)
		if loop.InPos.IsValid() {
			p.spacedString(" in", Pos{})
			p.wordJoin(loop.Items)
		}
	case *CStyleLoop:
		p.w.WriteString("((")
		if loop.Init == nil {
			p.space()
		}
		p.arithmExpr(loop.Init, false, false)
		p.w.WriteString("; ")
		p.arithmExpr(loop.Cond, false, false)
		p.w.WriteString("; ")
		p.arithmExpr(loop.Post, false, false)
		p.w.WriteString("))")
	}
}

func (p *Printer) arithmExpr(expr ArithmExpr, compact, spacePlusMinus bool) {
	if p.minify {
		compact = true
	}
	p.arithmExprRecurse(expr, compact, spacePlusMinus)
}

func (p *Printer) arithmExprRecurse(expr ArithmExpr, compact, spacePlusMinus bool) {
	switch expr := expr.(type) {
	case *Word:
		p.word(expr)
	case *BinaryArithm:
		// Left-associative chains like 1+2+3 nest along X. Print the leftmost
		// operand, then each operator and Y outwards, without recursing once
		// per operator.
		spine := []*BinaryArithm{expr}
		x := expr.X
		for {
			bx, ok := x.(*BinaryArithm)
			if !ok {
				break
			}
			spine = append(spine, bx)
			x = bx.X
		}
		p.arithmExprRecurse(x, compact, spacePlusMinus)
		for i := len(spine) - 1; i >= 0; i-- {
			expr := spine[i]
			if compact {
				p.w.WriteString(expr.Op.String())
				p.arithmExprRecurse(expr.Y, compact, false)
			} else {
				if expr.Op != Comma {
					p.space()
				}
				p.w.WriteString(expr.Op.String())
				p.space()
				p.arithmExprRecurse(expr.Y, compact, false)
			}
		}
	case *UnaryArithm:
		if expr.Post {
			p.arithmExprRecurse(expr.X, compact, spacePlusMinus)
			p.w.WriteString(expr.Op.String())
		} else {
			if spacePlusMinus {
				switch expr.Op {
				case Plus, Minus:
					p.space()
				}
			}
			p.w.WriteString(expr.Op.String())
			if expr.Op == Not && !compact {
				// "!" followed by a word triggers history expansion
				// in interactive shells; a space prevents that.
				p.space()
			}
			p.arithmExprRecurse(expr.X, compact, false)
		}
	case *ParenArithm:
		p.w.WriteByte('(')
		p.arithmExprRecurse(expr.X, false, false)
		p.w.WriteByte(')')
	case *FlagsArithm:
		p.w.WriteByte('(')
		p.w.WriteString(expr.Flags.Value)
		p.w.WriteByte(')')
		if expr.X != nil {
			p.wantSpace = spaceNotRequired
			old := p.zshSubscript
			p.zshSubscript = true
			p.arithmExprRecurse(expr.X, compact, false)
			p.zshSubscript = old
		}
	}
}

func (p *Printer) testExpr(expr TestExpr) {
	// Multi-line test expressions don't need to escape newlines.
	if expr.Pos().Line() > p.line {
		p.newlines(expr.Pos())
		p.spacePad(expr.Pos())
	} else if p.wantSpace == spaceRequired {
		p.space()
	}
	p.testExprSameLine(expr)
}

func (p *Printer) testExprSameLine(expr TestExpr) {
	p.advanceLine(expr.Pos().Line())
	switch expr := expr.(type) {
	case *Word:
		p.word(expr)
	case *BinaryTest:
		p.testExprSameLine(expr.X)
		p.space()
		p.w.WriteString(expr.Op.String())
		switch expr.Op {
		case AndTest, OrTest:
			p.wantSpace = spaceRequired
			p.testExpr(expr.Y)
		default:
			p.space()
			p.testExprSameLine(expr.Y)
		}
	case *UnaryTest:
		p.w.WriteString(expr.Op.String())
		p.space()
		p.testExprSameLine(expr.X)
	case *ParenTest:
		p.w.WriteByte('(')
		if startsWithLparen(expr.X) {
			p.wantSpace = spaceRequired
		} else {
			p.wantSpace = spaceNotRequired
		}
		p.testExpr(expr.X)
		p.w.WriteByte(')')
	}
}

func (p *Printer) word(w *Word) {
	p.wordParts(w.Parts, false)
	p.wantSpace = spaceRequired
}

// shellWord prints a word read by the shell grammar outside quotes, which may
// be the last on its line. A bare CR at its end is escaped, as otherwise
// the parser would read it back as part of a CRLF line ending.
func (p *Printer) shellWord(w *Word) {
	last := len(w.Parts) - 1
	if last >= 0 {
		if lit, ok := w.Parts[last].(*Lit); ok {
			if rest, ok := strings.CutSuffix(lit.Value, "\r"); ok &&
				(len(rest)-len(strings.TrimRight(rest, `\`)))%2 == 0 {
				lit2, w2 := *lit, *w
				lit2.Value = rest + "\\\r"
				w2.Parts = slices.Clone(w.Parts)
				w2.Parts[last] = &lit2
				w = &w2
			}
		}
	}
	p.word(w)
}

func (p *Printer) wordJoin(ws []*Word) {
	anyNewline := false
	for _, w := range ws {
		if pos := w.Pos(); pos.Line() > p.line && !p.singleLine {
			if !anyNewline {
				p.incLevel()
				anyNewline = true
			}
			p.bslashNewl()
		}
		p.spacePad(w.Pos())
		p.shellWord(w)
	}
	if anyNewline {
		p.decLevel()
	}
}

func (p *Printer) casePatternJoin(pats []*Word) {
	anyNewline := false
	for i, w := range pats {
		// Only valid situation for a literal 'esac' here is with a preceding left paran.
		if i == 0 && w.Lit() == "esac" {
			p.w.WriteString("(")
		}
		if i > 0 {
			p.spacedToken("|", Pos{})
		}
		if p.wantsNewline(w.Pos(), true) {
			if !anyNewline {
				p.incLevel()
				anyNewline = true
			}
			p.bslashNewl()
		} else {
			p.spacePad(w.Pos())
		}
		p.word(w)
	}
	if anyNewline {
		p.decLevel()
	}
}

func (p *Printer) elemJoin(elems []*ArrayElem, last []Comment) {
	p.incLevel()
	for _, el := range elems {
		var left []Comment
		for _, c := range el.Comments {
			if c.Pos().After(el.Pos()) {
				left = append(left, c)
				break
			}
			p.comments(c)
		}
		// Multi-line array expressions don't need to escape newlines.
		if el.Pos().Line() > p.line {
			p.newlines(el.Pos())
			p.spacePad(el.Pos())
		} else if p.wantSpace == spaceRequired {
			p.space()
		}
		if p.wroteIndex(el.Index) {
			p.w.WriteByte('=')
		}
		if el.Value != nil {
			p.shellWord(el.Value)
		}
		p.comments(left...)
	}
	if len(last) > 0 {
		p.comments(last...)
		p.flushComments()
	}
	p.decLevel()
}

func (p *Printer) stmt(s *Stmt) {
	// A list or pipeline is a left spine of statements holding BinaryCmd
	// nodes. Print the start of each spine statement on the way down, and the
	// rest of its BinaryCmd and statement on the way back up: the same order as
	// recursing through X, without one call per operator.
	var spine []*Stmt
	for {
		cmd, ok := s.Cmd.(*BinaryCmd)
		if !ok {
			break
		}
		p.stmtStart(s)
		// What command prints before a BinaryCmd's X.
		p.advanceLine(cmd.Pos().Line())
		p.spacePad(cmd.Pos())
		spine = append(spine, s)
		s = cmd.X
	}
	p.stmtStart(s)
	var startRedirs int
	if s.Cmd != nil {
		startRedirs = p.command(s.Cmd, s.Redirs)
	}
	p.stmtEnd(s, startRedirs)
	for i := len(spine) - 1; i >= 0; i-- {
		p.binaryCmdRest(spine[i].Cmd.(*BinaryCmd))
		p.stmtEnd(spine[i], 0)
	}
}

// stmtStart prints what precedes a statement's command.
func (p *Printer) stmtStart(s *Stmt) {
	p.wroteSemi = false
	if s.Negated {
		p.spacedString("!", s.Pos())
	}
}

// stmtEnd prints the redirects from startRedirs onwards and the terminator of
// a statement whose command has been printed.
func (p *Printer) stmtEnd(s *Stmt, startRedirs int) {
	p.incLevel()
	for _, r := range s.Redirs[startRedirs:] {
		if p.wantsNewline(r.OpPos, true) {
			p.bslashNewl()
		}
		if p.wantSpace == spaceRequired {
			p.spacePad(r.Pos())
		}
		if r.N != nil {
			p.writeLit(r.N.Value)
		}
		p.w.WriteString(r.Op.String())
		if p.spaceRedirects && (r.Op != DplIn && r.Op != DplOut) {
			p.space()
		} else {
			p.wantSpace = spaceRequired
		}
		// TODO: a heredoc is flushed at the next newline, even one within
		// a later redirect's word, as in `cat <<EOF <$(\n\techo\n)`,
		// placing the heredoc's body inside the command substitution.
		if r.Op == Hdoc || r.Op == DashHdoc {
			if p.err == nil {
				p.err = p.heredocWord(r)
			}
		} else {
			p.shellWord(r.Word)
		}
	}
	sep := s.Semicolon.IsValid() && s.Semicolon.Line() > p.line && !p.singleLine
	if sep || s.Background || s.Coprocess || s.Disown {
		if sep {
			p.bslashNewl()
		} else if !p.minify {
			p.space()
		}
		if s.Background {
			p.w.WriteString("&")
		} else if s.Coprocess {
			p.w.WriteString("|&")
		} else if s.Disown {
			p.w.WriteString("&|")
		} else {
			p.w.WriteString(";")
		}
		p.wroteSemi = true
		p.wantSpace = spaceRequired
	}
	p.decLevel()
}

func (p *Printer) printRedirsUntil(redirs []*Redirect, startRedirs int, pos Pos) int {
	for _, r := range redirs[startRedirs:] {
		if r.Pos().After(pos) || r.Op == Hdoc || r.Op == DashHdoc {
			break
		}
		if p.wantSpace == spaceRequired {
			p.spacePad(r.Pos())
		}
		if r.N != nil {
			p.writeLit(r.N.Value)
		}
		p.w.WriteString(r.Op.String())
		if p.spaceRedirects && (r.Op != DplIn && r.Op != DplOut) {
			p.space()
		} else {
			p.wantSpace = spaceRequired
		}
		p.shellWord(r.Word)
		startRedirs++
	}
	return startRedirs
}

func (p *Printer) command(cmd Command, redirs []*Redirect) (startRedirs int) {
	p.advanceLine(cmd.Pos().Line())
	p.spacePad(cmd.Pos())
	switch cmd := cmd.(type) {
	case *CallExpr:
		p.assigns(cmd.Assigns)
		if len(cmd.Args) > 0 {
			startRedirs = p.printRedirsUntil(redirs, startRedirs, cmd.Args[0].Pos())
		}
		if len(cmd.Args) <= 1 {
			p.wordJoin(cmd.Args)
			return startRedirs
		}
		p.wordJoin(cmd.Args[:1])
		startRedirs = p.printRedirsUntil(redirs, startRedirs, cmd.Args[1].Pos())
		p.wordJoin(cmd.Args[1:])
	case *Block:
		p.w.WriteByte('{')
		// avoid ; in an empty block
		p.wroteSemi = true
		p.wantSpace = spaceRequired
		// Forbid "foo()\n{ bar; }"
		p.wantNewline = p.wantNewline || p.funcNextLine
		p.nestedStmts(cmd.Stmts, cmd.Last, cmd.Rbrace)
		p.semiRsrv("}", cmd.Rbrace)
	case *IfClause:
		p.ifClause(cmd, false)
	case *Subshell:
		p.w.WriteByte('(')
		stmts := cmd.Stmts
		if len(stmts) > 0 && startsWithLparen(stmts[0]) {
			p.wantSpace = spaceRequired
			// Add a space between nested parentheses if we're printing them in a single line,
			// to avoid the ambiguity between `((` and `( (`.
			if (cmd.Lparen.Line() != stmts[0].Pos().Line() || len(stmts) > 1) && !p.singleLine {
				p.wantSpace = spaceNotRequired

				if p.minify {
					p.mustNewline = true
				}
			}
		} else if len(stmts) == 0 {
			// Zsh allows empty subshells, but prevent `()`
			// from looking like `() { anon-func; }`.
			p.wantSpace = spaceRequired
		} else {
			p.wantSpace = spaceNotRequired
		}

		p.spacePad(stmtsPos(cmd.Stmts, cmd.Last))
		p.nestedStmts(cmd.Stmts, cmd.Last, cmd.Rparen)
		p.closingParen(cmd.Stmts, cmd.Last, cmd.Lparen, cmd.Rparen)
	case *WhileClause:
		if cmd.Until {
			p.spacedString("until", cmd.Pos())
		} else {
			p.spacedString("while", cmd.Pos())
		}
		p.nestedStmts(cmd.Cond, cmd.CondLast, Pos{})
		p.semiOrNewl("do", cmd.DoPos)
		p.nestedStmts(cmd.Do, cmd.DoLast, cmd.DonePos)
		p.semiRsrv("done", cmd.DonePos)
	case *ForClause:
		if cmd.Select {
			p.w.WriteString("select ")
		} else {
			p.w.WriteString("for ")
		}
		p.loop(cmd.Loop)
		p.semiOrNewl("do", cmd.DoPos)
		p.nestedStmts(cmd.Do, cmd.DoLast, cmd.DonePos)
		p.semiRsrv("done", cmd.DonePos)
	case *BinaryCmd:
		p.stmt(cmd.X)
		p.binaryCmdRest(cmd)
	case *FuncDecl:
		if cmd.RsrvWord {
			p.spacedString("function", Pos{})
		}
		names := cmd.Names
		if cmd.Name != nil {
			names = []*Lit{cmd.Name}
		}
		escapes := p.w
		if p.w == &p.cols {
			escapes = p.cols.Writer // escape markers take no space in a name
		}
		var lastNameEnd Pos
		var lastLiteral string
		dollarName := false
		for i, name := range names {
			p.spacePad(Pos{})
			if i < len(cmd.nameWords) && cmd.nameWords[i] != nil {
				word := cmd.nameWords[i]
				lastLiteral = p.zshFuncName(name, word, escapes)
				lastNameEnd = word.End()
			} else if name != nil {
				lastLiteral = name.Value
				lastNameEnd = name.End()
				p.writeLitWithEscapes(name.Value, escapes)
			} else {
				continue
			}
			p.wantSpace = spaceRequired
			if prefix, ok := strings.CutSuffix(lastLiteral, "$"); ok {
				backslashes := len(prefix) - len(strings.TrimRight(prefix, `\`))
				dollarName = dollarName || backslashes%2 == 0
			}
		}
		if !cmd.RsrvWord || cmd.Parens {
			if strings.HasSuffix(lastLiteral, "$") || lastLiteral == "=" {
				// A Zsh tree can reach the printer without dialect information.
				// Keep () separate from a possible substitution opener.
				p.space()
			}
			p.w.WriteString("()")
			p.wantSpace = spaceNotRequired
		}
		bodyComments := cmd.Body.Comments
		if dollarName && cmd.RsrvWord && cmd.Body.Cmd == nil && len(cmd.Body.Redirs) == 0 {
			p.comments(bodyComments...)
			break
		}
		// A literal dollar can make the parser represent the rest of a
		// Zsh keyword declaration as a nested FuncDecl. If it starts on
		// the header line, keep it there so it still declares those names.
		headerLine := cmd.Pos().Line()
		if lastNameEnd.IsValid() {
			headerLine = lastNameEnd.Line()
		}
		bodyOnLaterLine := cmd.Body.Pos().Line() > headerLine
		nested, nestedFunc := cmd.Body.Cmd.(*FuncDecl)
		keywordWithoutParens := cmd.RsrvWord && !cmd.Parens
		bodyContinuesHeader := keywordWithoutParens && nestedFunc && cmd.Body.Pos().Line() == headerLine
		// Keep words and () from a short Zsh body out of the header.
		block, blockBody := cmd.Body.Cmd.(*Block)
		headerHasComments := cmd.RsrvWord && dollarName && !p.minify && len(bodyComments) > 0
		bodyNeedsNewline := headerHasComments || keywordWithoutParens && (bodyOnLaterLine &&
			(nestedFunc && !nested.RsrvWord || zshFuncBodyStartsWithDollarName(cmd.Body.Cmd)) ||
			dollarName && (!blockBody || p.minify && len(block.Stmts) == 0))
		if bodyNeedsNewline {
			p.advanceLine(headerLine)
			p.comments(bodyComments...)
			bodyComments = nil
		}
		if bodyNeedsNewline || p.funcNextLine && !bodyContinuesHeader {
			p.newline(Pos{}, false)
			p.indent()
		} else if !cmd.Parens || !p.minify {
			p.space()
		}
		p.advanceLine(cmd.Body.Pos().Line())
		p.comments(bodyComments...)
		p.stmt(cmd.Body)
	case *CaseClause:
		p.w.WriteString("case ")
		p.word(cmd.Word)
		p.w.WriteString(" in")
		p.advanceLine(cmd.In.Line())
		p.wantSpace = spaceRequired
		if p.swtCaseIndent {
			p.incLevel()
		}
		if len(cmd.Items) == 0 {
			// Apparently "case x in; esac" is invalid shell.
			p.mustNewline = true
		}
		for i, ci := range cmd.Items {
			var last []Comment
			for i, c := range ci.Comments {
				if c.Pos().After(ci.Pos()) {
					last = ci.Comments[i:]
					break
				}
				p.comments(c)
			}
			p.newlines(ci.Pos())
			p.spacePad(ci.Pos())
			p.casePatternJoin(ci.Patterns)
			p.w.WriteByte(')')
			if !p.minify {
				p.wantSpace = spaceRequired
			} else {
				p.wantSpace = spaceNotRequired
			}

			p.nestedStmts(ci.Stmts, ci.Last, ci.OpPos)
			p.level++
			if !p.minify || i != len(cmd.Items)-1 {
				if p.wantsNewline(ci.OpPos, false) {
					p.newlines(ci.OpPos)
					p.wantNewline = true
				}
				p.spacedToken(ci.Op.String(), ci.OpPos)
				p.advanceLine(ci.OpPos.Line())
				// avoid ; directly after tokens like ;;
				p.wroteSemi = true
			}
			p.comments(last...)
			p.flushComments()
			p.level--
		}
		p.comments(cmd.Last...)
		if p.swtCaseIndent {
			p.flushComments()
			p.decLevel()
		}
		p.semiRsrv("esac", cmd.Esac)
	case *ArithmCmd:
		p.w.WriteString("((")
		if cmd.Unsigned {
			p.w.WriteString("# ")
		}
		p.arithmExpr(cmd.X, false, false)
		p.w.WriteString("))")
	case *TestClause:
		p.w.WriteString("[[ ")
		p.incLevel()
		p.testExpr(cmd.X)
		p.decLevel()
		p.spacedString("]]", cmd.Right)
	case *DeclClause:
		p.spacedString(cmd.Variant.Value, cmd.Pos())
		p.assigns(cmd.Args)
	case *TimeClause:
		p.spacedString("time", cmd.Pos())
		if cmd.PosixFormat {
			p.spacedString("-p", cmd.Pos())
		}
		if cmd.Stmt != nil {
			p.stmt(cmd.Stmt)
		}
	case *CoprocClause:
		p.spacedString("coproc", cmd.Pos())
		if cmd.Name != nil {
			p.space()
			p.word(cmd.Name)
		}
		p.space()
		p.stmt(cmd.Stmt)
	case *LetClause:
		p.spacedString("let", cmd.Pos())
		for _, n := range cmd.Exprs {
			p.space()
			p.arithmExpr(n, true, false)
		}
	case *TestDecl:
		p.spacedString("@test", cmd.Pos())
		p.space()
		p.word(cmd.Description)
		p.space()
		p.stmt(cmd.Body)
	default:
		panic(fmt.Sprintf("syntax.Printer: unexpected node type %T", cmd))
	}
	return startRedirs
}

// zshFuncName writes the source spelling of a name. It returns the
// trailing unquoted literal fragment for the declaration boundary checks.
func (p *Printer) zshFuncName(name *Lit, word *Word, escapes bufWriter) string {
	if name == nil {
		// The original columns do not apply after reflow. Parameter
		// braces keep adjacent text from becoming subscripts or modifiers.
		padding, braces := p.keepPadding, p.keepParamBraces
		p.keepPadding, p.keepParamBraces = false, true
		p.advanceLine(word.Pos().Line())
		p.wordParts(word.Parts, false)
		p.keepPadding, p.keepParamBraces = padding, braces
		if lit, ok := word.Parts[len(word.Parts)-1].(*Lit); ok {
			return lit.Value
		}
		return ""
	}
	if value, ok := zshFuncNameValue(word); !ok || value != name.Value {
		spelling, err := Quote(name.Value, LangZsh)
		if err != nil && p.err == nil {
			p.err = err
		}
		p.writeLitWithEscapes(spelling, escapes)
		return spelling
	}
	savedSingleLine := p.singleLine
	p.singleLine = true
	p.advanceLine(word.Pos().Line())
	var lastLiteral string
	for _, part := range word.Parts {
		if lit, ok := part.(*Lit); ok {
			lastLiteral = lit.Value
			p.writeLitWithEscapes(lit.Value, escapes)
		} else {
			lastLiteral = ""
			p.wordPart(part, nil)
		}
		p.advanceLine(part.End().Line())
	}
	p.singleLine = savedSingleLine
	return lastLiteral
}

// zshFuncBodyStartsWithDollarName recognizes a call whose leading word
// would be read as another declaration name if joined to the header.
func zshFuncBodyStartsWithDollarName(cmd Command) bool {
	for binary, ok := cmd.(*BinaryCmd); ok; binary, ok = cmd.(*BinaryCmd) {
		cmd = binary.X.Cmd
	}
	call, ok := cmd.(*CallExpr)
	if !ok || len(call.Args) == 0 || call.Args[0].Lit() == "" {
		return false
	}
	parts := call.Args[0].Parts
	// A raw dollar obtained by ordinary word parsing is its own Lit.
	if parts[len(parts)-1].(*Lit).Value != "$" {
		return false
	}
	if len(parts) > 1 {
		return true
	}
	// A standalone dollar can also be the first word of the header
	// fallback. In that case an unsupported name follows it.
	for _, arg := range call.Args[1:] {
		if len(arg.Parts) != 1 || arg.Lit() == "" {
			return false
		}
	}
	return true
}

// binaryCmdRest prints the operator and Y of a BinaryCmd whose X has been printed.
func (p *Printer) binaryCmdRest(cmd *BinaryCmd) {
	if p.minify || p.singleLine || cmd.Y.Pos().Line() <= p.line {
		// leave p.nestedBinary untouched
		p.spacedToken(cmd.Op.String(), cmd.OpPos)
		p.advanceLine(cmd.Y.Pos().Line())
		p.stmt(cmd.Y)
		return
	}
	indent := !p.nestedBinary
	if indent {
		p.incLevel()
	}
	if p.binNextLine {
		if len(p.pendingHdocs) == 0 {
			p.bslashNewl()
		}
		p.spacedToken(cmd.Op.String(), cmd.OpPos)
		if len(cmd.Y.Comments) > 0 {
			p.wantSpace = spaceNotRequired
			p.newline(cmd.Y.Pos(), false)
			p.indent()
			p.comments(cmd.Y.Comments...)
			p.newline(Pos{}, false)
			p.indent()
		}
	} else {
		p.spacedToken(cmd.Op.String(), cmd.OpPos)
		p.advanceLine(cmd.OpPos.Line())
		p.comments(cmd.Y.Comments...)
		p.newline(Pos{}, false)
		p.indent()
	}
	p.advanceLine(cmd.Y.Pos().Line())
	_, p.nestedBinary = cmd.Y.Cmd.(*BinaryCmd)
	p.stmt(cmd.Y)
	if indent {
		p.decLevel()
	}
	p.nestedBinary = false
}

func (p *Printer) ifClause(ic *IfClause, elif bool) {
	if !elif {
		p.spacedString("if", ic.Pos())
	}
	p.nestedStmts(ic.Cond, ic.CondLast, Pos{})
	p.semiOrNewl("then", ic.ThenPos)
	thenEnd := ic.FiPos
	el := ic.Else
	if el != nil {
		thenEnd = el.Position
	}
	p.nestedStmts(ic.Then, ic.ThenLast, thenEnd)

	if el != nil && el.ThenPos.IsValid() {
		p.comments(ic.Last...)
		p.semiRsrv("elif", el.Position)
		p.ifClause(el, true)
		return
	}
	if el == nil {
		p.comments(ic.Last...)
	} else {
		var left []Comment
		for _, c := range ic.Last {
			if c.Pos().After(el.Position) {
				left = append(left, c)
				break
			}
			p.comments(c)
		}
		p.semiRsrv("else", el.Position)
		p.comments(left...)
		p.nestedStmts(el.Then, el.ThenLast, ic.FiPos)
		p.comments(el.Last...)
	}
	p.semiRsrv("fi", ic.FiPos)
}

func (p *Printer) stmtList(stmts []*Stmt, last []Comment) {
	sep := p.wantNewline || (len(stmts) > 0 && stmts[0].Pos().Line() > p.line)
	for i, s := range stmts {
		if i > 0 && p.singleLine && p.wantNewline && !p.wroteSemi {
			// In singleLine mode, ensure we use semicolons between
			// statements.
			p.w.WriteByte(';')
			p.wantSpace = spaceRequired
		}
		pos := s.Pos()
		var midComs, endComs []Comment
		for _, c := range s.Comments {
			// Comments after the end of this command. Note that
			// this includes "<<EOF # comment".
			if s.Cmd != nil && c.End().After(s.Cmd.End()) {
				endComs = append(endComs, c)
				break
			}
			// Comments between the beginning of the statement and
			// the end of the command.
			if c.Pos().After(pos) {
				midComs = append(midComs, c)
				continue
			}
			// The rest of the comments are before the entire
			// statement.
			p.comments(c)
		}
		if p.mustNewline || !p.minify || p.wantSpace == spaceRequired {
			p.newlines(pos)
		}
		p.advanceLine(pos.Line())
		p.comments(midComs...)
		p.stmt(s)
		p.comments(endComs...)
		p.wantNewline = true
	}
	if len(stmts) == 1 && !sep {
		p.wantNewline = false
	}
	p.comments(last...)
}

func (p *Printer) nestedStmts(stmts []*Stmt, last []Comment, closing Pos) {
	p.incLevel()
	switch {
	case len(stmts) > 1:
		// Force a newline if we find:
		//     { stmt; stmt; }
		p.wantNewline = true
	case closing.Line() > p.line && len(stmts) > 0 &&
		stmtsEnd(stmts, last).Line() < closing.Line():
		// Force a newline if we find:
		//     { stmt
		//     }
		p.wantNewline = true
	case len(p.pendingComments) > 0 && len(stmts) > 0:
		// Force a newline if we find:
		//     for i in a b # stmt
		//     do foo; done
		p.wantNewline = true
	}
	p.stmtList(stmts, last)
	if closing.IsValid() {
		p.flushComments()
	}
	p.decLevel()
}

func (p *Printer) assigns(assigns []*Assign) {
	p.incLevel()
	for _, a := range assigns {
		if p.wantsNewline(a.Pos(), true) {
			p.bslashNewl()
		} else {
			p.spacePad(a.Pos())
		}
		if a.Name != nil {
			p.writeLit(a.Name.Value)
			p.wroteIndex(a.Index)
			if a.Append {
				p.w.WriteByte('+')
			}
			if !a.Naked {
				p.w.WriteByte('=')
			}
		}
		if a.Value != nil {
			// Ensure we don't use an escaped newline after '=',
			// because that can result in indentation, thus
			// splitting "foo=bar" into "foo= bar".
			p.advanceLine(a.Value.Pos().Line())
			p.shellWord(a.Value)
		} else if a.Array != nil {
			p.wantSpace = spaceNotRequired
			p.w.WriteByte('(')
			p.elemJoin(a.Array.Elems, a.Array.Last)
			p.rightParen(a.Array.Rparen)
		}
		p.wantSpace = spaceRequired
	}
	p.decLevel()
}

type wantSpaceState uint8

const (
	spaceNotRequired wantSpaceState = iota
	spaceRequired                   // we should generally print a space or a newline next
	spaceWritten                    // we have just written a space or newline
)

// backquoteWriter quotes a printed command body for one enclosing pair of
// backquotes. The lexer removes this layer before it parses the body.
type backquoteWriter struct {
	bufWriter
	backslash bool
}

func (w *backquoteWriter) WriteByte(b byte) error {
	if w.backslash {
		w.backslash = false
		// Quote a backslash when the backquote lexer could consume it.
		// In particular, leave \] and \, intact for Zsh subscript scanning.
		if bquoteEscaped(b) || b == '\n' || b == '"' {
			if err := w.bufWriter.WriteByte('\\'); err != nil {
				return err
			}
		}
		if err := w.bufWriter.WriteByte('\\'); err != nil {
			return err
		}
	}
	switch b {
	case '\\':
		w.backslash = true
		return nil
	case '`':
		if err := w.bufWriter.WriteByte('\\'); err != nil {
			return err
		}
	}
	return w.bufWriter.WriteByte(b)
}

func (w *backquoteWriter) WriteString(s string) (int, error) {
	for i := range len(s) {
		if err := w.WriteByte(s[i]); err != nil {
			return i, err
		}
	}
	return len(s), nil
}

func (w *backquoteWriter) Write(b []byte) (int, error) {
	return w.WriteString(string(b))
}

// extraIndenter gives logical lines in a '<<-' heredoc body at least baseIndent
// leading tabs, preserving relative indentation beyond the first line. Physical
// lines following a continuation retain their exact bytes: Bash treats their
// leading tabs as data rather than indentation.
type extraIndenter struct {
	bufWriter
	baseIndent int

	firstIndent int
	firstChange int
	curLine     []byte

	// Joining applies only to unquoted heredocs. continued also covers
	// the end of a partial body printed while the indenter was bypassed.
	joinLines bool
	continued bool

	// Dash distinguishes a bare continuation at column one from an
	// indented backslash in an otherwise empty line.
	keepBareContinuation bool
}

func (e *extraIndenter) WriteByte(b byte) error {
	e.curLine = append(e.curLine, b)
	if b != '\n' {
		return nil
	}
	continued := e.continued
	e.continued = false
	if e.joinLines {
		// Pairs quote each other; only an odd trailing run escapes newline.
		backslashes := 0
		for i := len(e.curLine) - 2; i >= 0 && e.curLine[i] == '\\'; i-- {
			backslashes++
		}
		e.continued = backslashes%2 != 0
	}
	if e.keepBareContinuation && e.continued && len(e.curLine) == 2 {
		e.bufWriter.Write(e.curLine)
		e.curLine = e.curLine[:0]
		return nil
	}
	if continued {
		// Keep physical indentation where it affects the body, including
		// tabs on an otherwise empty continued line. Leave newline visible so tabwriter ends the row and retains
		// the existing alignment of subsequent logical lines.
		e.bufWriter.WriteByte(tabwriter.Escape)
		e.bufWriter.Write(e.curLine[:len(e.curLine)-1])
		e.bufWriter.WriteByte(tabwriter.Escape)
		e.bufWriter.WriteByte('\n')
		e.curLine = e.curLine[:0]
		return nil
	}
	trimmed := bytes.TrimLeft(e.curLine, "\t")
	if len(trimmed) == 1 {
		// no tabs if this is an empty line, i.e. "\n"
		e.bufWriter.Write(trimmed)
		e.curLine = e.curLine[:0]
		return nil
	}

	lineIndent := len(e.curLine) - len(trimmed)
	if e.firstIndent < 0 {
		// This is the first heredoc line we add extra indentation to.
		// Keep track of how much we indented.
		e.firstIndent = lineIndent
		e.firstChange = e.baseIndent - lineIndent
		lineIndent = e.baseIndent

	} else if lineIndent < e.firstIndent {
		// This line did not have enough indentation; simply indent it
		// like the first line.
		lineIndent = e.baseIndent
	} else {
		// This line had plenty of indentation. Add the extra
		// indentation that the first line had, for consistency.
		lineIndent += e.firstChange
	}
	e.bufWriter.WriteByte(tabwriter.Escape)
	for range lineIndent {
		e.bufWriter.WriteByte('\t')
	}
	e.bufWriter.WriteByte(tabwriter.Escape)
	e.writeEscapingControls(trimmed)
	e.curLine = e.curLine[:0]
	return nil
}

// writeEscapingControls writes a line, wrapping literal HT/VT/FF outside an existing
// escape sequence in [tabwriter.Escape] so that the tabwriter treats it as
// literal content rather than a column separator turned into spaces.
func (e *extraIndenter) writeEscapingControls(line []byte) {
	escaped := false
	for _, b := range line {
		switch b {
		case tabwriter.Escape:
			escaped = !escaped
		case '\t', '\v', '\f':
			if !escaped {
				e.bufWriter.WriteByte(tabwriter.Escape)
				e.bufWriter.WriteByte(b)
				e.bufWriter.WriteByte(tabwriter.Escape)
				continue
			}
		}
		e.bufWriter.WriteByte(b)
	}
}

func hasHeredocIndent(w bufWriter) bool {
	for {
		switch wq := w.(type) {
		case *extraIndenter:
			return true
		case *backquoteWriter:
			w = wq.bufWriter
		default:
			return false
		}
	}
}

// withoutHeredocIndent bypasses the indenters while retaining any backquote
// escaping. Call it at a line boundary, when the indenters have no buffered
// output. The returned function restores the writer chain and can suppress
// indentation on the line where writing resumes.
func withoutHeredocIndent(w *bufWriter) func(keepLine bool) {
	switch wrapped := (*w).(type) {
	case *extraIndenter:
		*w = wrapped.bufWriter
		restore := withoutHeredocIndent(w)
		return func(keepLine bool) {
			if restore != nil {
				restore(keepLine)
			}
			if keepLine {
				wrapped.continued = true
			}
			*w = wrapped
		}
	case *backquoteWriter:
		return withoutHeredocIndent(&wrapped.bufWriter)
	}
	return nil
}

func (e *extraIndenter) WriteString(s string) (int, error) {
	for i := range len(s) {
		e.WriteByte(s[i])
	}
	return len(s), nil
}

func (e *extraIndenter) Write(b []byte) (int, error) {
	for i := range len(b) {
		e.WriteByte(b[i])
	}
	return len(b), nil
}

func startsWithLparen(node Node) bool {
	// Loop rather than recurse down the left spine of a long list.
	for {
		switch n := node.(type) {
		case *Stmt:
			node = n.Cmd
		case *BinaryCmd:
			node = n.X
		case *Subshell:
			return true // keep ( (
		case *ArithmCmd:
			return true // keep ( ((
		default:
			return false
		}
	}
}

func endsWithRparen(node Node) bool {
	switch node := node.(type) {
	case *Stmt:
		if node.Background || node.Coprocess || node.Disown || len(node.Redirs) > 0 {
			return false
		}
		return endsWithRparen(node.Cmd)
	case *BinaryCmd:
		return endsWithRparen(node.Y)
	case *Subshell:
		return true // keep ) )
	case *ArithmCmd:
		return true // keep )) )
	}
	return false
}
