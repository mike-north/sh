package syntax_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/go-quicktest/qt"
	"github.com/google/go-cmp/cmp/cmpopts"

	"mvdan.cc/sh/v3/internal"
	"mvdan.cc/sh/v3/syntax"
	"mvdan.cc/sh/v3/syntax/typedjson"
)

func TestZshParameterContinuation(t *testing.T) {
	t.Parallel()
	// Digests cover the complete typed AST, including byte positions.
	// The first format pass uses the bytes recorded from a119ecd1.
	data, err := os.ReadFile("testdata/zsh-continued-param-a119ecd1.json")
	qt.Assert(t, qt.IsNil(err))
	type shellResult struct {
		Out, Stderr string
		Exit        int
	}
	type streamResult struct {
		Error, SHA256, Printed string
	}
	var fixtures []struct {
		Name, Source, SHA256, Printed, Error string
		ReparseError, UnstableThirdPrint     string
		ReparsePass                          int
		BracketArithmetic                    bool
		Shell                                shellResult
		ShellByPass                          map[int]shellResult
		StreamByPass                         map[int]streamResult
	}
	qt.Assert(t, qt.IsNil(json.Unmarshal(data, &fixtures)))
	positions := cmpopts.EquateComparable(syntax.Pos{})
	for _, fixture := range fixtures {
		t.Run(fixture.Name, func(t *testing.T) {
			parser := syntax.NewParser(syntax.Variant(syntax.LangZsh))
			printer := syntax.NewPrinter()
			internal.SetPrinterVariant(printer, int(syntax.LangZsh))
			sources := []string{fixture.Source}
			for pass := 1; pass <= 3; pass++ {
				src := sources[pass-1]
				msg := qt.Commentf("format %d: %q", pass, src)
				file, err := parser.Parse(strings.NewReader(src), "<standard input>")
				stream, streamErr := parser.Parse(iotest.OneByteReader(strings.NewReader(src)), "<standard input>")
				if alternate, ok := fixture.StreamByPass[pass]; ok {
					// The base's option lookahead can see fewer bytes
					// with a one-byte reader. Pin both reader outcomes.
					if alternate.Error != "" {
						qt.Assert(t, qt.IsNotNil(streamErr), msg)
						qt.Check(t, qt.Equals(streamErr.Error(), "<standard input>:"+alternate.Error), msg)
					} else {
						qt.Assert(t, qt.IsNil(streamErr), msg)
						stream.Name = ""
						var tree bytes.Buffer
						qt.Assert(t, qt.IsNil(typedjson.Encode(&tree, stream)), msg)
						digest := sha256.Sum256(tree.Bytes())
						qt.Check(t, qt.Equals(fmt.Sprintf("%x", digest), alternate.SHA256), msg)
						var streamed strings.Builder
						qt.Assert(t, qt.IsNil(printer.Print(&streamed, stream)), msg)
						qt.Check(t, qt.Equals(streamed.String(), alternate.Printed), msg)
					}
				} else {
					qt.Check(t, qt.CmpEquals(streamErr, err, positions), msg)
					if err == nil && streamErr == nil {
						qt.Check(t, qt.CmpEquals(stream, file, positions), msg)
					}
				}
				baseRejects := pass == 1 && fixture.Error != ""
				if baseRejects {
					qt.Assert(t, qt.IsNotNil(err), msg)
					qt.Check(t, qt.Equals(err.Error(), fixture.Error), msg)
					break
				}
				if pass == fixture.ReparsePass {
					// The base's first print can move a continuation after
					// a hash, where its parser rejects it on the next pass.
					qt.Assert(t, qt.IsNotNil(err), msg)
					qt.Check(t, qt.Equals(err.Error(), fixture.ReparseError), msg)
					break
				}
				qt.Assert(t, qt.IsNil(err), msg)
				var printed strings.Builder
				qt.Assert(t, qt.IsNil(printer.Print(&printed, file)), msg)
				if pass == 1 {
					switch {
					case fixture.BracketArithmetic:
						// Outside parameter expansions, Zsh's bracket
						// arithmetic retains its arithmetic AST.
						count := 0
						syntax.Walk(file, func(n syntax.Node) bool {
							if exp, ok := n.(*syntax.ArithmExp); ok && exp.Bracket {
								count++
							}
							return true
						})
						qt.Check(t, qt.Equals(count, 1), msg)
						qt.Check(t, qt.IsTrue(strings.Contains(printed.String(), "$[")), msg)
					case fixture.Error == "":
						var tree bytes.Buffer
						file.Name = "" // shfmt -tojson on stdin omits the file name.
						qt.Assert(t, qt.IsNil(typedjson.Encode(&tree, file)), msg)
						digest := sha256.Sum256(bytes.TrimSpace(tree.Bytes()))
						qt.Check(t, qt.Equals(fmt.Sprintf("%x", digest), fixture.SHA256), msg)
						qt.Check(t, qt.Equals(printed.String(), fixture.Printed), msg)
					}
				}
				if pass == 3 {
					want := src
					if fixture.UnstableThirdPrint != "" {
						// The base can re-indent the continued operand
						// on each pass. Pin its third print there.
						want = fixture.UnstableThirdPrint
					}
					qt.Check(t, qt.Equals(printed.String(), want), msg)
				}
				sources = append(sources, printed.String())
			}
			t.Run("shell", func(t *testing.T) {
				dir := t.TempDir()
				for pass, src := range sources {
					got, stderr, err := syntax.RunZshContinuationOracle(t, dir, src)
					msg := qt.Commentf("format %d: %q", pass, src)
					want := fixture.Shell
					if formatted, ok := fixture.ShellByPass[pass]; ok {
						// These bytes reproduce the base formatter's
						// change in Zsh output.
						want = formatted
					}
					if want.Exit != 0 {
						var exitErr *exec.ExitError
						qt.Assert(t, qt.ErrorAs(err, &exitErr), msg)
						qt.Check(t, qt.Equals(exitErr.ExitCode(), want.Exit), msg)
					} else {
						qt.Assert(t, qt.IsNil(err), msg)
					}
					qt.Check(t, qt.Equals(string(got), want.Out), msg)
					qt.Check(t, qt.Equals(stderr, want.Stderr), msg)
				}
			})
		})
	}
}
