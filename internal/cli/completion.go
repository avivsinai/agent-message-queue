package cli

import (
	"fmt"
	"os"
	"strings"
)

func runCompletion(args []string) error {
	if len(args) == 0 || isHelp(args[0]) {
		return writeStdoutLine("Usage:\n  amq completion <bash|zsh|fish>\n\nGenerate shell completion scripts.\n\nExamples:\n  eval \"$(amq completion bash)\"\n  amq completion zsh > \"${fpath[1]}/_amq\"\n  amq completion fish > ~/.config/fish/completions/amq.fish")
	}
	if len(args) > 1 {
		return UsageError("unexpected argument: %s. Usage: amq completion <bash|zsh|fish>", args[1])
	}
	shell := args[0]
	switch shell {
	case "bash":
		return generateBashCompletion()
	case "zsh":
		return generateZshCompletion()
	case "fish":
		return generateFishCompletion()
	default:
		return UsageError("unsupported shell: %s (supported: bash, zsh, fish)", shell)
	}
}

func walkCommandGroups(entries []CommandInfo, parent string, visit func(string, *CommandInfo)) {
	for i := range entries {
		cmd := &entries[i]
		path := cmd.Name
		if parent != "" {
			path = parent + " " + cmd.Name
		}
		if len(cmd.Children) > 0 {
			visit(path, cmd)
		}
		walkCommandGroups(cmd.Children, path, visit)
	}
}

func commandCasePattern(path string) string {
	if strings.Contains(path, " ") {
		return `"` + path + `"`
	}
	return path
}

func generateBashCompletion() error {
	topList := strings.Join(append(commandNames(commands), "help"), " ")
	var caseBranches strings.Builder
	walkCommandGroups(commands, "", func(path string, cmd *CommandInfo) {
		fmt.Fprintf(&caseBranches, "            %s) COMPREPLY=($(compgen -W \"%s\" -- \"${cur}\")) ;;\n",
			commandCasePattern(path), strings.Join(commandNames(cmd.Children), " "))
	})

	script := fmt.Sprintf(`#!/usr/bin/env bash
# amq shell completions for bash
# Usage: eval "$(amq completion bash)"

_amq() {
    local cur path
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    path="${COMP_WORDS[*]:1:COMP_CWORD-1}"

    local commands="%s"

    case "${path}" in
%s            *) ;;
    esac

    if [ ${#COMPREPLY[@]} -gt 0 ]; then
        return 0
    fi
    if [ "${COMP_CWORD}" -eq 1 ]; then
        COMPREPLY=($(compgen -W "${commands}" -- "${cur}"))
    fi
}
complete -F _amq amq
`, topList, caseBranches.String())

	_, err := fmt.Fprint(os.Stdout, script)
	return err
}

func generateZshCompletion() error {
	// Build top-level command descriptions.
	var cmdEntries strings.Builder
	for _, cmd := range commands {
		// Escape single quotes in summary.
		summary := strings.ReplaceAll(cmd.Summary, "'", "'\\''")
		fmt.Fprintf(&cmdEntries, "        '%s:%s'\n", cmd.Name, summary)
	}
	// "completion" is already in the registry; also include "help".
	fmt.Fprintf(&cmdEntries, "        'help:Show help for a command'\n")

	var subcmdCases strings.Builder
	walkCommandGroups(commands, "", func(path string, cmd *CommandInfo) {
		fmt.Fprintf(&subcmdCases, "        %s)\n            local -a subcmds\n            subcmds=(\n", commandCasePattern(path))
		for _, child := range cmd.Children {
			summary := strings.ReplaceAll(child.Summary, "'", "'\\''")
			fmt.Fprintf(&subcmdCases, "                '%s:%s'\n", child.Name, summary)
		}
		fmt.Fprintf(&subcmdCases, "            )\n            _describe 'subcommand' subcmds\n            ;;\n")
	})

	script := fmt.Sprintf(`#compdef amq
# amq shell completions for zsh
# Usage: amq completion zsh > "${fpath[1]}/_amq" && compinit

_amq() {
    local -a commands
    commands=(
%s    )

    if (( CURRENT == 2 )); then
        _describe 'command' commands
        return
    fi

    case "${(j: :)words[2,-2]}" in
%s        *)
            ;;
    esac
}
_amq "$@"
`, cmdEntries.String(), subcmdCases.String())

	_, err := fmt.Fprint(os.Stdout, script)
	return err
}

func generateFishCompletion() error {
	var buf strings.Builder

	buf.WriteString(`# amq shell completions for fish
# Usage: amq completion fish | source
#    or: amq completion fish > ~/.config/fish/completions/amq.fish

function __amq_using_command
    set -l tokens (commandline -opc)
    set -e tokens[1]
    test (string join ' ' -- $tokens) = "$argv[1]"
end

`)

	// Top-level commands.
	for _, cmd := range commands {
		desc := strings.ReplaceAll(cmd.Summary, "'", "\\'")
		fmt.Fprintf(&buf, "complete -c amq -n '__fish_use_subcommand' -a %s -d '%s'\n",
			cmd.Name, desc)
	}
	// "completion" is already in the registry; also include "help".
	fmt.Fprintf(&buf, "complete -c amq -n '__fish_use_subcommand' -a help -d 'Show help for a command'\n")

	walkCommandGroups(commands, "", func(path string, cmd *CommandInfo) {
		buf.WriteString("\n")
		for _, child := range cmd.Children {
			desc := strings.ReplaceAll(child.Summary, "'", "\\'")
			fmt.Fprintf(&buf, "complete -c amq -n '__amq_using_command \"%s\"' -a %s -d '%s'\n",
				path, child.Name, desc)
		}
	})

	_, err := fmt.Fprint(os.Stdout, buf.String())
	return err
}
