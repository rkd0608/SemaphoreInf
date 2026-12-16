package main

import (
	"fmt"
	"github.com/semaphoreinf/platform/cmd/sema-app/term"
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
	if m := writerMode(out); m.Interactive {
		_, err := fmt.Fprintln(out, strings.Join(completionSetup(m, shell), "\n"))
		return err
	}
	_, err := io.WriteString(out, script.String())
	return err
}

// completionInstall is the one line that loads the script in each shell. Piped output
// is the script itself, so these lines and a plain redirect both work.
var completionInstall = map[string]struct{ command, then string }{
	"bash": {`echo 'eval "$(sema-app completion bash)"' >> ~/.bashrc`, "Then open a new shell."},
	"zsh":  {`echo 'source <(sema-app completion zsh)' >> ~/.zshrc`, "Then open a new shell. compinit must run first in ~/.zshrc."},
	"fish": {"sema-app completion fish > ~/.config/fish/completions/sema-app.fish", "Then open a new shell."},
}

// completionSetup explains how to install the script instead of printing it at a terminal.
func completionSetup(m term.Mode, shell string) []string {
	how := completionInstall[shell]
	return []string{
		m.Header("completion", shell), "",
		m.Next(how.command, ""), "",
		"  " + m.Paint(term.ToneMuted, how.then),
		"  " + m.Paint(term.ToneMuted, "Tab completes commands and their actions."),
		"  " + m.Paint(term.ToneDim, "Piped, this command prints the script itself."),
	}
}
