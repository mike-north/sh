//go:build linux

package syntax_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"mvdan.cc/sh/v3/internal"
	"mvdan.cc/sh/v3/syntax"
	"mvdan.cc/sh/v3/syntax/typedjson"
)

type shellOracle struct {
	lang       syntax.LangVariant
	name       string
	args       []string
	lineNumber *regexp.Regexp
}

var differentialShells = []shellOracle{
	{syntax.LangBash, "bash", []string{"--noprofile", "--norc"}, regexp.MustCompile(`(?m)^(bash: (?:command substitution: )?line )[0-9]+(:)`)},
	{syntax.LangBats, "bash", []string{"--noprofile", "--norc"}, regexp.MustCompile(`(?m)^(bash: (?:command substitution: )?line )[0-9]+(:)`)},
	{syntax.LangPOSIX, "dash", nil, regexp.MustCompile(`(?m)^(dash: )[0-9]+(:)`)},
	{syntax.LangMirBSDKorn, "mksh", nil, regexp.MustCompile(`(?m)^([EW]: mksh(?:: <stdin>)?\[)[0-9]+(\]:)`)},
	{syntax.LangZsh, "zsh", []string{"-f"}, regexp.MustCompile(`(?m)^(zsh:)[0-9]+(:)`)},
}

type shellObservation struct {
	Status         int
	Stdout, Stderr string
}

func (shell shellOracle) run(t *testing.T, scratch, input string, syntaxOnly bool) shellObservation {
	t.Helper()
	dir, err := os.MkdirTemp(scratch, "shell-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)

	args := append([]string{"-i", "PATH=/usr/bin:/bin", shell.name}, shell.args...)
	if syntaxOnly {
		args = append(args, "-n")
	}
	args = append(args, "-s")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/env", args...)
	syntax.KillCommandOnTestExit(cmd)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(input)
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	// An ordinary shell exit can also leave a background command running.
	// Clean up its group even if Run returned the shell's own exit status.
	if cmd.Process != nil {
		if cleanupErr := cmd.Cancel(); cleanupErr != nil && !errors.Is(cleanupErr, os.ErrProcessDone) {
			t.Fatalf("clean up %s: %v", shell.name, cleanupErr)
		}
	}
	var exit *exec.ExitError
	status := 0
	switch {
	case ctx.Err() != nil:
		t.Fatalf("%s timed out: %v", shell.name, ctx.Err())
	case err == nil:
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		status = exit.ExitCode()
	default:
		t.Fatalf("run %s: %v", shell.name, err)
	}
	diagnostics := shell.lineNumber.ReplaceAllString(stderr.String(), "${1}N${2}")
	// Bash's EOF warning also reports the physical line of the opener.
	if shell.name == "bash" {
		diagnostics = bashHeredocWarningLine.ReplaceAllString(diagnostics, "${1}N${2}")
		diagnostics = bashEchoedErrorSource.ReplaceAllString(diagnostics, "")
	}
	return shellObservation{status, stdout.String(), diagnostics}
}

var (
	bashHeredocWarningLine = regexp.MustCompile(`(?m)^(bash: (?:command substitution: )?line N: warning: here-document at line )[0-9]+( delimited by end-of-file)`)
	bashEchoedErrorSource  = regexp.MustCompile("(?m)^bash: (?:command substitution: )?line N: `[^\\n]*'\\n")
)

type divergenceKey struct {
	Case, Variant, Stage string
}

type differentialDifference struct {
	divergenceKey
	Want, Got string
}

type knownDifferentialDifference struct {
	Case              string
	Variants, Stages  []string
	Want, Got, Reason string
}

func TestShellDifferential(t *testing.T) {
	if os.Getenv("SH_DIFFERENTIAL") != "1" {
		t.Skip("set SH_DIFFERENTIAL=1 to run the real-shell matrix")
	}
	for _, name := range []string{"env", "bash", "dash", "mksh", "zsh"} {
		if info, err := os.Stat("/usr/bin/" + name); err != nil || info.Mode()&0111 == 0 {
			t.Fatalf("required executable /usr/bin/%s is unavailable", name)
		}
	}

	scratch := t.TempDir()
	cases := differentialCorpus()
	known := readDifferentialDivergences(t, cases)
	for _, fixture := range cases {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()
			for _, shell := range differentialShells {
				t.Run(shell.lang.String(), func(t *testing.T) {
					t.Parallel()
					check := func(stage, want, got string) {
						t.Helper()
						key := divergenceKey{fixture.name, shell.lang.String(), stage}
						exception, listed := known[key]
						if got == want {
							if listed {
								t.Errorf("obsolete divergence for %s/%s at %s: both results are %q", key.Case, key.Variant, stage, got)
							}
							return
						}
						if listed && exception.Want == want && exception.Got == got {
							return
						}
						record, err := json.Marshal(differentialDifference{divergenceKey: key, Want: want, Got: got})
						if err != nil {
							t.Fatal(err)
						}
						t.Errorf("unlisted divergence %s\nsource: %q", record, fixture.source)
					}
					checkDifferentialCase(t, scratch, fixture, shell, check)
				})
			}
		})
	}
}

func readDifferentialDivergences(t *testing.T, cases []differentialCase) map[divergenceKey]knownDifferentialDifference {
	t.Helper()
	names := make(map[string]bool)
	for _, fixture := range cases {
		if fixture.name == "" || fixture.source == "" || names[fixture.name] {
			t.Fatalf("invalid or duplicate corpus case %q", fixture.name)
		}
		names[fixture.name] = true
	}
	f, err := os.Open("testdata/differential/divergences.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	variants := make(map[string]bool)
	for _, shell := range differentialShells {
		variants[shell.lang.String()] = true
	}
	known := make(map[divergenceKey]knownDifferentialDifference)
	scanner := bufio.NewScanner(f)
	for line := 1; scanner.Scan(); line++ {
		var item knownDifferentialDifference
		decoder := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&item); err != nil {
			t.Fatalf("divergences.jsonl:%d: %v", line, err)
		}
		if !names[item.Case] || len(item.Variants) == 0 || len(item.Stages) == 0 || item.Reason == "" || item.Want == item.Got {
			t.Fatalf("divergences.jsonl:%d: invalid entry %+v", line, item)
		}
		for _, variant := range item.Variants {
			if !variants[variant] {
				t.Fatalf("divergences.jsonl:%d: unknown variant %q", line, variant)
			}
			for _, stage := range item.Stages {
				key := divergenceKey{item.Case, variant, stage}
				if _, ok := known[key]; ok {
					t.Fatalf("divergences.jsonl:%d: duplicate entry %+v", line, key)
				}
				known[key] = item
			}
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return known
}

func checkDifferentialCase(t *testing.T, scratch string, fixture differentialCase, shell shellOracle, check func(stage, want, got string)) {
	t.Helper()
	originalSyntax := shell.run(t, scratch, fixture.source, true)
	original := shell.run(t, scratch, fixture.source, false)
	compareWithShell := func(stage, printed string) {
		t.Helper()
		gotSyntax := shell.run(t, scratch, printed, true)
		check(stage+"/syntax", syntaxAcceptance(originalSyntax), syntaxAcceptance(gotSyntax))
		got := shell.run(t, scratch, printed, false)
		check(stage+"/run", describeObservation(original), describeObservation(got))
	}
	if fixture.legacyJSON != "" {
		data, err := os.Open(filepath.Join("typedjson/testdata/heredoc", fixture.legacyJSON+".json"))
		if err != nil {
			t.Fatal(err)
		}
		defer data.Close()
		legacy, err := typedjson.Decode(data)
		if err != nil {
			t.Fatal(err)
		}
		// Match shfmt --from-json, with no explicit printer language.
		var out strings.Builder
		if err := syntax.NewPrinter().Print(&out, legacy); err != nil {
			t.Fatal(err)
		}
		compareWithShell("legacy-json", out.String())
	}

	parse := func(input string) (*syntax.File, error) {
		tree, err := syntax.NewParser(syntax.Variant(shell.lang), syntax.KeepComments(true)).Parse(strings.NewReader(input), "")
		switch failure := err.(type) {
		case nil, syntax.LangError:
			return tree, err
		case syntax.ParseError:
			// The default nesting limit still uses a legacy ParseError.
			if !strings.HasPrefix(failure.Text, "nesting is deeper than ") {
				return tree, err
			}
		}
		t.Fatalf("unexpected parser failure for %q: %v", input, err)
		return tree, err
	}
	tree, err := parse(fixture.source)
	// Even with -n, shells can defer expansion errors to execution.
	// Record syntax acceptance independently of runtime diagnostics.
	wantSyntax := syntaxAcceptance(originalSyntax)
	gotSyntax := wantSyntax
	if (originalSyntax.Status == 0) != (err == nil) {
		gotSyntax = parserAcceptance(err)
	}
	check("parse", wantSyntax, gotSyntax)
	if err != nil {
		return
	}
	facts := make(map[string]string)
	checkDifferentialFacts(fixture.name, shell.lang, tree, func(stage, want, got string) {
		check(stage, want, got)
		facts[stage] = got
	})

	var encoded bytes.Buffer
	if err := typedjson.Encode(&encoded, tree); err != nil {
		t.Fatal(err)
	}
	decoded, err := typedjson.Decode(&encoded)
	if err != nil {
		t.Fatal(err)
	}
	decodedTree, ok := decoded.(*syntax.File)
	if !ok {
		t.Fatalf("typed JSON returned %T for a parsed file", decoded)
	}
	checkDifferentialFacts(fixture.name, shell.lang, decodedTree, func(stage, _, got string) {
		check("typedjson/"+stage, facts[stage], got)
	})

	checkError := func(stage, success string, err error) bool {
		got := success
		if err != nil {
			got = err.Error()
		}
		check(stage, success, got)
		return err == nil
	}
	for _, mode := range []struct {
		name    string
		dialect bool
		opts    []syntax.PrinterOption
	}{
		{name: "default"},
		{name: "dialect", dialect: true},
		{name: "minify", dialect: true, opts: []syntax.PrinterOption{syntax.Minify(true)}},
	} {
		print := func(node syntax.Node) (string, error) {
			printer := syntax.NewPrinter(mode.opts...)
			if mode.dialect {
				internal.SetPrinterVariant(printer, int(shell.lang))
			}
			var out strings.Builder
			err := printer.Print(&out, node)
			return out.String(), err
		}
		first, err := print(tree)
		if !checkError(mode.name+"/print", "printed", err) {
			continue
		}
		compareWithShell(mode.name+"/first", first)
		fromJSON, err := print(decodedTree)
		if err != nil {
			t.Fatal(err)
		}
		check(mode.name+"/typedjson", first, fromJSON)

		reparsed, err := parse(first)
		if !checkError(mode.name+"/reparse", "accepted", err) {
			continue
		}
		second, err := print(reparsed)
		if !checkError(mode.name+"/reprint", "printed", err) {
			continue
		}
		compareWithShell(mode.name+"/second", second)
		check(mode.name+"/idempotence", first, second)
	}

}

func syntaxAcceptance(got shellObservation) string {
	if got.Status == 0 {
		return "accepted"
	}
	return "rejected"
}

func parserAcceptance(err error) string {
	if err == nil {
		return "accepted"
	}
	return "rejected: " + err.Error()
}

func describeObservation(got shellObservation) string {
	return fmt.Sprintf("status %d, stdout %q, stderr %q", got.Status, got.Stdout, got.Stderr)
}
