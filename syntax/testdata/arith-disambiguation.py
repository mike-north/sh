#!/usr/bin/env python3
"""Compare shell behavior with shfmt's AST, first print, and second print.

Usage: python3 syntax/testdata/arith-disambiguation.py HEAD_SHFMT [BASE_SHFMT]
The report is JSON Lines. Each row includes shell results, both print passes,
and the types of substitutions in the original AST.
"""
import argparse
import json
import pathlib
import subprocess
import tempfile


CONT = "\\\n"
PRINTF = "printf '<%s>\\n' "
SHELLS = {
    "bash": ["bash"],
    "bats": ["bash"],
    "posix": ["dash"],
    "mksh": ["mksh"],
    "zsh": ["zsh", "-f"],
}


def inputs():
    # The arithmetic repros from sh-ast#125 and the PR #7 and #9 test
    # history cover comment, quote, heredoc, and backquote boundaries.
    bodies = {
        "sum": "1+2))",
        "inequality": "1 !" + CONT + "= 2))",
        "nested parens": "1+(2*3)))",
        "nested expansion": "$((1+2))+3))",
        "nested split": "$(" + CONT + "(1+2))+3))",
        "left shift": "4<<2))",
        "split closer": "1)" + CONT + ")",
        "multiple closer continuations": "1)" + CONT * 2 + ")tail",
        "separated closer": "printf first) )",
        "fallback": "printf first); printf second)",
        "adjacent closer": "printf first))",
        "comment with closers": "printf first # ))\n); printf second)",
        "comment before adjacent closers": "printf first # )\n));",
        "comment with quote and closers": "printf one # ' ))\n); printf two)",
        "comment with opener": "printf first # (\n); printf second)",
        "comment with quote": "printf first # '\n); printf second)",
        "single-quoted closers": "printf 'a))'; printf one); printf second)",
        "double-quoted closers": 'printf "a))"; printf one); printf second)',
        "single-quoted opener": "printf %s '('))",
        "balanced quote": 'printf "a(b)"; printf one); printf second)',
        "backquotes": "printf '%s' `printf ')'`); printf second)",
        "backquotes at adjacent closers": "printf '%s' `printf ')'`));",
        "heredoc with closers": "cat <<'END'\n))\nEND\n); printf second)",
        "heredoc with opener": "cat <<'END'\n(\nEND\n); printf second)",
        "case pattern": "case x in x) printf first;; esac); printf second)",
        "tilde assignment": "a=~~~~~~~~1; printf %s \"$a\"); printf second)",
        "leading continuation": CONT + "printf first); printf second)",
        "continuation inside argument": "printf fir" + CONT + "st); printf second)",
        "continuation before separated closers": "printf fir" + CONT + "st) )",
        "two continuations inside arguments": "printf fir" + CONT + "st; printf ta"
        + CONT + "il); printf second)",
        "ordinary newline in fallback": "\nprintf first); printf second)",
        "fallback with parenthesized case pattern": "case x in (x) printf first;; esac); printf second)",
        "arithmetic with ordinary command": "$(printf 4) + 3))",
        "arithmetic with parameter operand": "${a:-4} + 3))",
        "backquote and nested arithmetic": "`printf %s $((1+2))` + 4))",
        "multiline printed subshell": "printf first; printf '\\n'\"$((1 + 2))\") )",
    }
    for name, body in bodies.items():
        for spelling, opener in {
            "compact": "$((",
            "split": "$(" + CONT + "(",
            "split twice": "$(" + CONT * 2 + "(",
            "both sites": "$" + CONT + "(" + CONT + "(",
            "spaced control": "$( (",
        }.items():
            for quote in ('', '"'):
                label = f"{name}, {spelling}" + (", quoted" if quote else "")
                yield label, PRINTF + quote + opener + body + quote + "\n"
    yield "parameter operand with comment", (
        'x=ok; ' + PRINTF + '"${x:+$(' + CONT + '(printf first # ))\n); printf second)}"\n'
    )
    yield "heredoc arithmetic", "cat <<EOF\n$((" + "1)" + CONT + ")\nEOF\n"
    yield "heredoc continued opener", "cat <<EOF\n$(" + CONT + "(1+2))\nEOF\n"
    yield "fallback inside arithmetic", "echo $(( $((printf 1); printf 2 # kept\n) + 0 ))\n"
    yield "fallback inside command and arithmetic", 'echo $(( $(echo "$((printf 1); printf 2)") + 0 ))\n'
    yield "backquote shields fallback inside arithmetic", 'echo $(( `echo "$((printf 1); printf 2)"` + 0 ))\n'


def run(command, source, directory):
    result = subprocess.run(
        command, input=source, cwd=directory,
        text=True, capture_output=True, timeout=5,
    )
    return {"exit": result.returncode, "stdout": result.stdout, "stderr": result.stderr}


def substitutions(value):
    if isinstance(value, dict):
        if value.get("Type") in ("ArithmExp", "CmdSubst"):
            yield value["Type"]
        for item in value.values():
            yield from substitutions(item)
    elif isinstance(value, list):
        for item in value:
            yield from substitutions(item)


def format_result(binary, variant, source, shell, directory):
    cmd = [binary, "-ln", variant]
    parsed = run(cmd + ["-to-json"], source, directory)
    if parsed["exit"]:
        return {"error": parsed["stderr"]}
    result = {"substitutions": list(substitutions(json.loads(parsed["stdout"])))}
    result["typedjson"] = run(cmd + ["-from-json"], parsed["stdout"], directory)
    for mode, options in {"default": [], "minify": ["-mn"]}.items():
        first = run(cmd + options, source, directory)
        result[mode] = {"first": first}
        if not first["exit"]:
            second = run(cmd + options, first["stdout"], directory)
            result[mode].update(
                shell_first=run(shell, first["stdout"], directory),
                second=second,
            )
            if not second["exit"]:
                result[mode]["shell_second"] = run(shell, second["stdout"], directory)
    return result


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("head", type=pathlib.Path)
    cli.add_argument("base", nargs="?", type=pathlib.Path)
    args = cli.parse_args()
    binaries = {"head": args.head.resolve()}
    if args.base:
        binaries["base"] = args.base.resolve()
    with tempfile.TemporaryDirectory() as directory:
        for name, source in inputs():
            for variant, shell_args in SHELLS.items():
                shell = ["env", "-i", "PATH=/usr/bin:/bin", *shell_args]
                row = {
                    "case": name,
                    "source": source,
                    "variant": variant,
                    "shell": run(shell, source, directory),
                }
                for label, binary in binaries.items():
                    row[label] = format_result(binary, variant, source, shell, directory)
                print(json.dumps(row))


if __name__ == "__main__":
    main()
