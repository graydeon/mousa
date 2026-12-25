#!/usr/bin/env python3
"""Fail when documented mousa commands use names or flags absent from usage."""

import re
import shlex
import subprocess
import sys
from pathlib import Path

OPERATORS = "|&;<>()"
NESTED_COMMANDS = {"agent", "collection", "hooks", "notes", "trail"}
GLOBAL_FLAGS = {"-store", "-endpoint"}


def logical_lines(lines):
    pending = ""
    for line in lines:
        stripped = line.rstrip()
        if stripped.endswith("\\"):
            pending += stripped[:-1] + " "
            continue
        yield pending + stripped
        pending = ""
    if pending:
        yield pending.rstrip()


def command_sources(path):
    text = path.read_text(encoding="utf-8")
    shell_lines = []
    in_shell = False
    for line in text.splitlines():
        if line == "```sh":
            in_shell = True
            continue
        if line == "```" and in_shell:
            in_shell = False
            continue
        if in_shell:
            shell_lines.append(line)
    for line in logical_lines(shell_lines):
        yield line, True
    for span in re.findall(r"`([^`\n]*(?:\./)?mousa\b[^`\n]*)`", text):
        yield span, False


def shell_tokens(text):
    lexer = shlex.shlex(text, posix=True, punctuation_chars=OPERATORS)
    lexer.whitespace_split = True
    lexer.commenters = ""
    try:
        tokens = list(lexer)
    except ValueError:
        return []
    args = []
    for token in tokens[1:]:
        if token and all(char in OPERATORS for char in token):
            break
        args.append(token)
    return args


def invocations(source, shell_block):
    if shell_block:
        bare = re.match(r"\s*(mousa)(\s|$)", source)
    else:
        bare = re.match(r"(mousa)(\s|$)", source)
    dotted = re.search(r"(?<![\w.-])(\./mousa)(\s|$)", source)
    match = dotted or bare
    if not match:
        return
    yield source[match.start(1):]


def usage_commands(usage):
    commands = {}
    in_commands = False
    current = None
    for line in usage.splitlines():
        if line == "commands:":
            in_commands = True
            continue
        if in_commands and line and not line.startswith(" "):
            in_commands = False
            current = None
        if not in_commands:
            continue
        if re.match(r"^  \S", line):
            first = line.strip().split()[0]
            current = None if first.startswith("-") else first
            if current:
                commands.setdefault(current, []).append(line)
        elif current and line.startswith("    "):
            commands[current].append(line)
    return commands


def usage_option_sections(usage):
    sections = {}
    current = None
    headings = {
        "query options": "query",
        "sync options": "sync",
        "directory sync options": "directory sync",
        "operation reasons": "operation reasons",
    }
    for line in usage.splitlines():
        heading = next((name for prefix, name in headings.items() if line.startswith(prefix)), None)
        if heading:
            current = heading
            sections.setdefault(current, [])
            continue
        if current and line and not line.startswith(" "):
            current = None
        elif current:
            sections[current].append(line)
    return sections


def check(binary, paths):
    result = subprocess.run(
        [binary], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True
    )
    usage = result.stdout
    commands = usage_commands(usage)
    sections = usage_option_sections(usage)
    errors = []
    seen = set()
    for path in paths:
        for source, shell_block in command_sources(Path(path)):
            for invocation in invocations(source, shell_block):
                args = shell_tokens(invocation)
                if not args or tuple(args) in seen:
                    continue
                seen.add(tuple(args))
                index = 0
                while index < len(args) and args[index] in GLOBAL_FLAGS:
                    if args[index] not in usage:
                        errors.append(f"{path}: {invocation}: {args[index]} absent from usage")
                    index += 2
                if index >= len(args):
                    continue
                command = args[index]
                if command not in commands:
                    errors.append(f"{path}: {invocation}: command {command!r} absent from usage")
                    continue
                command_usage = "\n".join(commands[command])
                if command != "version":
                    command_usage += "\n" + "\n".join(sections.get("operation reasons", []))
                if command == "query":
                    command_usage += "\n" + "\n".join(sections.get("query", []))
                elif command == "sync":
                    command_usage += "\n" + "\n".join(sections.get("sync", []))
                    command_usage += "\n" + "\n".join(sections.get("directory sync", []))
                if command in NESTED_COMMANDS and index + 1 < len(args):
                    subcommand = args[index + 1]
                    if re.fullmatch(r"[a-z][a-z-]*", subcommand) and not re.search(
                        rf"\b{re.escape(subcommand)}\b", command_usage
                    ):
                        errors.append(
                            f"{path}: {invocation}: subcommand {command} {subcommand!r} absent from usage"
                        )
                for token in args[index + 1:]:
                    if not token.startswith("--"):
                        continue
                    flag = token.split("=", 1)[0]
                    if flag not in command_usage:
                        errors.append(f"{path}: {invocation}: flag {flag} absent from {command} usage")
    return errors, len(seen)


def main():
    if len(sys.argv) < 3:
        print("usage: check_doc_commands.py MOUSA_BINARY DOC...", file=sys.stderr)
        return 2
    errors, count = check(sys.argv[1], sys.argv[2:])
    if errors:
        for error in errors:
            print(error, file=sys.stderr)
        return 1
    print(f"documented commands match usage ({count} unique invocations)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
