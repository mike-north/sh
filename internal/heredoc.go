// Copyright (c) 2026, Daniel Martí <mvdan@mvdan.cc>
// See LICENSE for licensing information

package internal

import "strings"

// HeredocPartial lets typed JSON preserve whether the source had a closer
// without exposing a new Go field. The interpreter also uses it to
// distinguish partial bodies from old trees lacking closing positions.
var HeredocPartial func(redirect any) *bool

// HeredocLiteralNeedsNewline reports whether the last literal of a heredoc
// without a recorded closing position needs a terminating newline.
func HeredocLiteralNeedsNewline(value string, stripTabs bool, start, end uint) bool {
	if strings.HasSuffix(value, "\n") {
		return false
	}
	if stripTabs && end > start && end-start > uint(len(value)) {
		// Legacy trees have no ClosePos, but the last literal's span still
		// includes the closer. Tabs on that line belong to its indentation.
		tail := value[strings.LastIndexByte(value, '\n')+1:]
		if tail != "" && strings.Trim(tail, "\t") == "" {
			return false
		}
	}
	return true
}
