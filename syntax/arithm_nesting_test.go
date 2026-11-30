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
