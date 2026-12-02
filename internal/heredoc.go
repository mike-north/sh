// Copyright (c) 2026, Daniel Martí <mvdan@mvdan.cc>
// See LICENSE for licensing information

package internal

import "strings"

// HeredocInfo preserves parser information used by the printer and runner.
type HeredocInfo uint8

const (
	HeredocPartial HeredocInfo = 1 << iota // the source ended the body without a closing word
	HeredocZsh                             // the ANSI-C delimiter uses Zsh quote removal
)

// RedirectHeredocInfo lets typed JSON preserve parser information without
// exposing a public field on syntax.Redirect.
var RedirectHeredocInfo func(redirect any) *HeredocInfo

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
