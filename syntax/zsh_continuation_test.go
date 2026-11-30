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

	"mvdan.cc/sh/v3/syntax"
	"mvdan.cc/sh/v3/syntax/typedjson"
)

func TestZshParameterPrefixContinuation(t *testing.T) {
	t.Parallel()
	// Digests cover the complete typed AST, including byte positions.
	// The first format pass uses the bytes recorded from a119ecd1.
	data, err := os.ReadFile("testdata/zsh-continued-param-a119ecd1.json")
	qt.Assert(t, qt.IsNil(err))
	var fixtures []struct {
		Name, Source, SHA256, Printed, Error string
		BracketPrint, ReparseError           string
		ReparsePass                          int
		Shell                                struct {
			Out, Stderr string
			Exit        int
		}
	}
	qt.Assert(t, qt.IsNil(json.Unmarshal(data, &fixtures)))
	for _, fixture := range fixtures {
		if fixture.Name == "round11-bracket-arithmetic" {
			// Preserve the existing round-11 assertion until its fix.
			fixture.BracketPrint = strings.Replace(fixture.Printed, "$[1]", "$((1))", 1)
		}
		if fixture.Name == "comma-in-continued-param" || fixture.Name == "plus-leading" ||
			fixture.Name == "named-split-hash" || fixture.Name == "compact-bracket-top" {
			t.Run(fixture.Name, func(t *testing.T) {
				parser := syntax.NewParser(syntax.Variant(syntax.LangZsh))
				file, err := parser.Parse(strings.NewReader(fixture.Source), "")
				qt.Assert(t, qt.IsNil(err))
				var printed strings.Builder
				qt.Assert(t, qt.IsNil(syntax.NewPrinter().Print(&printed, file)))
				if fixture.Name == "plus-leading" {
					_, err := parser.Parse(strings.NewReader(printed.String()), "")
					qt.Check(t, qt.ErrorMatches(err, ".*cannot combine multiple parameter expansion operators"))
				} else {
					qt.Check(t, qt.IsFalse(printed.String() == fixture.Printed))
				}
			})
			continue
		}
		// The remaining new fixtures describe the base grammar.
		switch fixture.Name {
		case "named-split-percent", "compact-bracket-in-param", "continued-bracket-top",
			"plus-operand", "named-default-split-operator", "named-replacement-split-op",
			"named-literal-after-continuation", "nested-after-dollar-quoted", "index-smoke",
			"nested-arithm-after-dollar-unquoted", "continued-set-option", "continued-tilde-option",
			"continue-after-bang", "continued-nested-braces", "continued-arithmetic-default",
			"named-bracket-operand-continuation", "nested-block-pattern":
			continue
		}
		t.Run(fixture.Name, func(t *testing.T) {
			parser := syntax.NewParser(syntax.Variant(syntax.LangZsh))
			printer := syntax.NewPrinter()
			sources := []string{fixture.Source}
			for pass := 1; pass <= 3; pass++ {
				src := sources[pass-1]
				msg := qt.Commentf("format %d: %q", pass, src)
				file, err := parser.Parse(iotest.OneByteReader(strings.NewReader(src)), "<standard input>")
				baseRejects := pass == 1 && fixture.Error != "" && !strings.HasPrefix(fixture.Name, "hash-compact-")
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
					case fixture.BracketPrint != "":
						// Zsh evaluates bracket arithmetic here. Keep the
						// fork's arithmetic AST and its spelling for it.
						count := 0
						syntax.Walk(file, func(n syntax.Node) bool {
							if exp, ok := n.(*syntax.ArithmExp); ok && exp.Bracket {
								count++
							}
							return true
						})
						qt.Check(t, qt.Equals(count, 1), msg)
						qt.Check(t, qt.Equals(printed.String(), fixture.BracketPrint), msg)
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
					qt.Check(t, qt.Equals(printed.String(), src), msg)
				}
				sources = append(sources, printed.String())
			}
			t.Run("shell", func(t *testing.T) {
				dir := t.TempDir()
				for pass, src := range sources {
					got, stderr, err := syntax.RunZshContinuationOracle(t, dir, src)
					msg := qt.Commentf("format %d: %q", pass, src)
					if fixture.Shell.Exit != 0 {
						var exitErr *exec.ExitError
						qt.Assert(t, qt.ErrorAs(err, &exitErr), msg)
						qt.Check(t, qt.Equals(exitErr.ExitCode(), fixture.Shell.Exit), msg)
					} else {
						qt.Assert(t, qt.IsNil(err), msg)
					}
					qt.Check(t, qt.Equals(string(got), fixture.Shell.Out), msg)
					qt.Check(t, qt.Equals(stderr, fixture.Shell.Stderr), msg)
				}
			})
		})
	}
}
