// Copyright (c) 2016, Daniel Martí <mvdan@mvdan.cc>
// See LICENSE for licensing information

// Package syntax implements parsing and formatting of shell programs.
// It supports POSIX Shell, Bash, and mksh.
//
// The parser and printer decode Unicode scalar values in ANSI-C quoted
// heredoc delimiters as UTF-8 regardless of locale. Unsupported delimiters
// include ones with invalid UTF-8, embedded newlines, a leading tab after
// <<-. In Bash and Bats, they also include bytes that would receive Bash's
// internal quote marker. In files using non-ASCII Unicode escapes in
// heredoc delimiters, the parser rejects
// any bare carriage return outside quotes or heredoc bodies. It also rejects
// a backslash followed by a carriage return outside a CR-preserving literal,
// even in the middle of a word.
// The printer derives a heredoc's closing line from its emitted opener.
// The printer reports an error for a source heredoc that uses a non-ASCII
// Unicode escape and has no matched closing line.
package syntax
