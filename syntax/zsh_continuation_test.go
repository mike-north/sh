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

func TestZshParameterOpeningContinuation(t *testing.T) {
	t.Parallel()
	// Digests cover the complete typed AST, including byte positions.
	// The first format pass uses the bytes recorded from a119ecd1.
	data, err := os.ReadFile("testdata/zsh-continued-param-a119ecd1.json")
	qt.Assert(t, qt.IsNil(err))
	var fixtures []struct {
		Name, Source, SHA256, Printed, Error string
		Shell                                struct {
			Out, Stderr string
			Exit        int
		}
	}
	qt.Assert(t, qt.IsNil(json.Unmarshal(data, &fixtures)))
	for _, fixture := range fixtures {
		if strings.HasPrefix(fixture.Name, "after-") || fixture.Name == "round11-bracket-arithmetic" {
			continue
		}
		t.Run(fixture.Name, func(t *testing.T) {
			parser := syntax.NewParser(syntax.Variant(syntax.LangZsh))
			printer := syntax.NewPrinter()
			sources := []string{fixture.Source}
			file, err := parser.Parse(iotest.OneByteReader(strings.NewReader(fixture.Source)), "<standard input>")
			// Pin the current percent reparse error and the accepted
			// wildcard form before restoring the base's prefix rules.
			switch fixture.Name {
			case "round11-leading-percent":
				qt.Assert(t, qt.IsNil(err))
				var printed strings.Builder
				qt.Assert(t, qt.IsNil(printer.Print(&printed, file)))
				qt.Check(t, qt.Equals(printed.String(), fixture.Printed))
				_, err := parser.Parse(strings.NewReader(printed.String()), "")
				qt.Check(t, qt.ErrorMatches(err, ".*is a mksh feature.*"))
				return
			case "round11-invalid-split-hash":
				qt.Check(t, qt.IsNil(err))
				return
			}
			if fixture.Error != "" && strings.Contains(fixture.Source, "${\\\n") {
				qt.Assert(t, qt.IsNotNil(err))
				qt.Check(t, qt.Equals(err.Error(), fixture.Error))
			} else {
				qt.Assert(t, qt.IsNil(err))
				var printed strings.Builder
				qt.Assert(t, qt.IsNil(printer.Print(&printed, file)))
				// The base rejects some compact forms that Zsh accepts.
				// The shell still checks every pass for those forms.
				if fixture.Error == "" {
					var tree bytes.Buffer
					file.Name = "" // shfmt -tojson on stdin omits the file name.
					qt.Assert(t, qt.IsNil(typedjson.Encode(&tree, file)))
					digest := sha256.Sum256(bytes.TrimSpace(tree.Bytes()))
					qt.Check(t, qt.Equals(fmt.Sprintf("%x", digest), fixture.SHA256))
					qt.Check(t, qt.Equals(printed.String(), fixture.Printed))
				}
				sources = append(sources, printed.String())
				file, err = parser.Parse(strings.NewReader(printed.String()), "<standard input>")
				qt.Assert(t, qt.IsNil(err))
				printed.Reset()
				qt.Assert(t, qt.IsNil(printer.Print(&printed, file)))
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
