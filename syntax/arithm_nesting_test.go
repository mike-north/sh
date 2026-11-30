// Copyright (c) 2026, Daniel Martí <mvdan@mvdan.cc>
// See LICENSE for licensing information

package syntax

import (
	"strings"
	"testing"
)

func BenchmarkNestedCompactArithmetic(b *testing.B) {
	src := "echo " + strings.Repeat("$((", 256) + "1" + strings.Repeat("))", 256)
	p := NewParser(Variant(LangBash))
	r := strings.NewReader(src)
	b.ReportAllocs()
	b.SetBytes(int64(len(src)))
	for b.Loop() {
		r.Reset(src)
		if _, err := p.Parse(r, ""); err != nil {
			b.Fatal(err)
		}
	}
}

func TestNestedCompactArithmeticAllocations(t *testing.T) {
	src := "echo " + strings.Repeat("$((", 256) + "1" + strings.Repeat("))", 256)
	p := NewParser(Variant(LangBash))
	r := strings.NewReader(src)
	allocs := testing.AllocsPerRun(5, func() {
		r.Reset(src)
		if _, err := p.Parse(r, ""); err != nil {
			t.Fatal(err)
		}
	})
	// The base needs about 271 allocations here. The compact path
	// should not allocate for lookahead.
	if allocs > 280 {
		t.Fatalf("nested compact arithmetic allocated %.0f times", allocs)
	}
}

func BenchmarkNestedSplitArithmetic(b *testing.B) {
	for _, tc := range []struct {
		name, source string
		valid        bool
	}{
		{"arithmetic", "echo " + strings.Repeat("$(\\\n(", 256) + "1" + strings.Repeat("))", 256), true},
		{"command", "echo " + strings.Repeat("$(\\\n(a=", 256) + ":" + strings.Repeat("); printf 1)", 256), true},
		{"incomplete", "echo " + strings.Repeat("$(\\\n(a=", 256) + ":", false},
	} {
		b.Run(tc.name, func(b *testing.B) {
			p := NewParser(Variant(LangBash))
			r := strings.NewReader(tc.source)
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.source)))
			for b.Loop() {
				r.Reset(tc.source)
				if _, err := p.Parse(r, ""); (err == nil) != tc.valid {
					b.Fatalf("unexpected parse result: %v", err)
				}
			}
		})
	}
}
