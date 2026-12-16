package main

import (
	"fmt"
	"io"
	"strings"
)

// Completion scripts use the same command and action names as help. The shell retains
// its usual filename completion where the CLI has no positional candidates.
func writeCLICompletion(out io.Writer, shell string) error {
	names := make([]string, 0, len(cliCommands))
	for _, command := range cliCommands {
		if !command.operator {
			names = append(names, command.name)
		}
	}
	commands := strings.Join(names, " ")
	var script strings.Builder
	switch shell {
	case "bash":
		fmt.Fprintf(&script, `# sema-app Bash completion
_sema_app() {
    local choices candidate
    case "$COMP_CWORD" in
        1) choices='%s --help --version' ;;
        2) case "${COMP_WORDS[1]}" in
`, commands)
		for _, command := range cliCommands {
			if command.actions != "" && !command.operator {
				fmt.Fprintf(&script, "            %s) choices='%s --help' ;;\n", command.name, command.actions)
			}
		}
		fmt.Fprintf(&script, `            help) choices='%s' ;;
            *) choices='--help' ;;
        esac ;;
    esac
    COMPREPLY=()
    if [[ -n "$choices" ]]; then
        while IFS= read -r candidate; do
            COMPREPLY+=("$candidate")
        done < <(compgen -W "$choices" -- "${COMP_WORDS[COMP_CWORD]}")
    fi
}
complete -o default -F _sema_app sema-app
`, commands)
	case "zsh":
		fmt.Fprintf(&script, `# sema-app Zsh completion. Source after compinit.
_sema_app() {
    local -a candidates
    case $CURRENT in
        2) candidates=(%s --help --version) ;;
        3) case $words[2] in
`, commands)
		for _, command := range cliCommands {
			if command.actions != "" && !command.operator {
				fmt.Fprintf(&script, "            %s) candidates=(%s --help) ;;\n", command.name, command.actions)
			}
		}
		fmt.Fprintf(&script, `            help) candidates=(%s) ;;
            *) candidates=(--help) ;;
        esac ;;
    esac
    if (( ${#candidates} )); then
        _describe 'sema-app' candidates || _files
    else
        _files
    fi
}
compdef _sema_app sema-app
`, commands)
	case "fish":
		fmt.Fprintln(&script, "# sema-app Fish completion")
		fmt.Fprintf(&script, "complete -c sema-app -n '__fish_use_subcommand' -f -a '%s'\n", commands)
		fmt.Fprintln(&script, "complete -c sema-app -n '__fish_use_subcommand' -l version -l help")
		for _, command := range cliCommands {
			if command.operator {
				continue
			}
			choices := command.actions
			if command.name == "help" {
				choices = commands
			}
			if choices != "" {
				// Match the first word after sema-app and only complete its next word.
				fmt.Fprintf(&script, "complete -c sema-app -n 'set -l words (commandline -opc); test (count $words) -eq 2; and test \"$words[2]\" = %s' -f -a '%s'\n", command.name, choices)
			}
		}
	default:
		return fmt.Errorf("unsupported completion shell %q", shell)
	}
	_, err := io.WriteString(out, script.String())
	return err
}
