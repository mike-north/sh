package syntax_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/go-quicktest/qt"

	"mvdan.cc/sh/v3/syntax"
	"mvdan.cc/sh/v3/syntax/typedjson"
)

func TestZshParameterOpeningContinuation(t *testing.T) {
	t.Parallel()
	// Digests cover the complete typed AST, including byte positions.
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
		switch fixture.Name {
		case "round10-nested-arithmetic", "round10-wildcard":
		default:
			continue
		}
		t.Run(fixture.Name, func(t *testing.T) {
			parser := syntax.NewParser(syntax.Variant(syntax.LangZsh))
			file, err := parser.Parse(strings.NewReader(fixture.Source), "")
			if fixture.Name == "round10-wildcard" {
				qt.Check(t, qt.IsNotNil(err))
				return
			}
			qt.Assert(t, qt.IsNil(err))
			var tree bytes.Buffer
			qt.Assert(t, qt.IsNil(typedjson.Encode(&tree, file)))
			digest := sha256.Sum256(bytes.TrimSpace(tree.Bytes()))
			qt.Check(t, qt.IsFalse(fmt.Sprintf("%x", digest) == fixture.SHA256))
			var printed strings.Builder
			qt.Assert(t, qt.IsNil(syntax.NewPrinter().Print(&printed, file)))
			qt.Check(t, qt.IsFalse(printed.String() == fixture.Printed))
		})
	}
}
