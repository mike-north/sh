# Shell differential corpus

Run from the repository root on Ubuntu 26.04 with Bash, dash, mksh and Zsh
installed in `/usr/bin`.

```sh
SH_DIFFERENTIAL=1 go test -count=1 -run '^TestShellDifferential$' ./syntax
```

The corpus lives in `syntax/differential_corpus_test.go`. Case names identify
the sh-ast issue or downstream review that supplied the input. The `arith/`
cases preserve the matrix from the earlier arithmetic-disambiguation
harness. Source strings preserve tabs, CR, NUL and missing final newlines.
The date fixture defines a deterministic `date` stub. The wrapper-assignment
fixture uses an `env` stub that checks its arguments.

Each input runs in Bash, dash, mksh and Zsh, paired with the fork's Bash,
POSIX, mksh and Zsh variants. Bash also serves as the oracle for Bats on
these inputs, which use ordinary shell syntax. Each oracle starts under
`env -i PATH=/usr/bin:/bin` in a fresh scratch directory. The harness checks
native syntax acceptance separately from execution, since a shell can
defer expansion errors until it executes the script. An oracle timeout
stops the shell's process group. Parser resource refusals fail the test.

The default API printer, dialect-configured printer and minifier each
reparse and print the first output. Both printed forms must preserve the
original shell's syntax acceptance, exit status, stdout and stderr. The
second print must match the first byte for byte. The harness compares
printing and selected AST facts through typed JSON. Saved pre-fix heredoc
trees are also checked against the original shell input. Native diagnostics
have their physical source line numbers normalized. Bash's echoed copy of
an offending input line is also omitted from the diagnostic comparison.

`divergences.jsonl` records exact expected and observed results for each
listed case, variant and stage. Entries can group variants or stages that
share both results. When a case fails, the test emits its original source
and the mismatch. Verify the shell result before adding an exception and
record the reason. The test also fails when a reached comparison agrees
despite having an exception. Remove the resolved #141 entries when
combining this corpus with the parallel shast-141 fix.

- [sh-ast#125](https://github.com/mike-north/sh-ast/issues/125)
- [sh-ast#128](https://github.com/mike-north/sh-ast/issues/128)
- [sh-ast#133](https://github.com/mike-north/sh-ast/issues/133)
- [sh-ast#135](https://github.com/mike-north/sh-ast/issues/135)
- [sh-ast#137](https://github.com/mike-north/sh-ast/issues/137)
- [sh-ast#138](https://github.com/mike-north/sh-ast/issues/138)
- [sh-ast#141](https://github.com/mike-north/sh-ast/issues/141)
