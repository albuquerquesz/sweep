// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 the sweep authors.

package cli

import "fmt"

const completionHelp = `Usage: sweep completion bash|zsh|fish

Print a shell completion script. To install it:

  bash  sweep completion bash > ~/.local/share/bash-completion/completions/sweep
  zsh   sweep completion zsh > "${fpath[1]}/_sweep"    (or: source <(sweep completion zsh))
  fish  sweep completion fish > ~/.config/fish/completions/sweep.fish
`

const bashCompletion = `# bash completion for sweep
_sweep() {
    local cur prev cmds
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    cmds="status check clean scan guard waybar config history doctor completion version help"
    if [[ $COMP_CWORD -eq 1 ]]; then
        COMPREPLY=($(compgen -W "$cmds --help --version --json --waybar" -- "$cur"))
        return
    fi
    case "${COMP_WORDS[1]}" in
        status)     COMPREPLY=($(compgen -W "--json --waybar --help" -- "$cur")) ;;
        check)      COMPREPLY=($(compgen -W "--dry-run --no-wait --help" -- "$cur")) ;;
        clean)
            if [[ "$prev" == "--level" ]]; then
                COMPREPLY=($(compgen -W "safe deep" -- "$cur"))
            else
                COMPREPLY=($(compgen -W "--level --safe --deep --dry-run --yes -y --notify --help" -- "$cur"))
            fi ;;
        scan)       COMPREPLY=($(compgen -W "--json --help" -- "$cur")) ;;
        history)    COMPREPLY=($(compgen -W "--json --limit --help" -- "$cur")) ;;
        guard)      COMPREPLY=($(compgen -W "install uninstall status --dry-run --system --replace-disk-guard --json --help" -- "$cur")) ;;
        config)     COMPREPLY=($(compgen -W "path edit init --force --help" -- "$cur")) ;;
        doctor)     COMPREPLY=($(compgen -W "--help" -- "$cur")) ;;
        completion) COMPREPLY=($(compgen -W "bash zsh fish" -- "$cur")) ;;
    esac
}
complete -F _sweep sweep
`

const zshCompletion = `#compdef sweep
# zsh completion for sweep. Save as _sweep in a directory on $fpath, or
# load it directly with: source <(sweep completion zsh)
_sweep() {
    local -a cmds
    cmds=(
        'status:free space, level and reclaimable estimate'
        'check:evaluate thresholds, notify or auto-clean'
        'clean:run the cleanup plan'
        'scan:list reclaimable items'
        'guard:install prevention timers and settings'
        'waybar:JSON line for waybar'
        'config:show or edit the config'
        'history:past runs'
        'doctor:diagnose the setup'
        'completion:shell completion script'
        'version:print the version'
    )
    if (( CURRENT == 2 )); then
        _describe 'command' cmds
        return
    fi
    case "${words[2]}" in
        status)     _arguments '--json[print JSON]' '--waybar[one JSON line for waybar]' ;;
        check)      _arguments '--dry-run[change nothing]' '--no-wait[do not wait for the Clean now button]' ;;
        clean)      _arguments '--level[clean level]:level:(safe deep)' '--safe[same as --level safe]' '--deep[same as --level deep]' '--dry-run[show the plan only]' '(--yes -y)'{--yes,-y}'[do not ask]' '--notify[notify the result]' ;;
        scan)       _arguments '--json[print JSON]' ;;
        history)    _arguments '--json[print JSON]' '--limit[entries]:n:' ;;
        guard)      _arguments '1:action:(install uninstall status)' '--dry-run' '--system' '--replace-disk-guard' '--json' ;;
        config)     _arguments '1:action:(path edit init)' '--force[overwrite (init)]' ;;
        completion) _arguments '1:shell:(bash zsh fish)' ;;
    esac
}
if [[ "$funcstack[1]" == "_sweep" ]]; then
    _sweep "$@"
else
    compdef _sweep sweep
fi
`

const fishCompletion = `# fish completion for sweep
set -l cmds status check clean scan guard waybar config history doctor completion version help
complete -c sweep -f
complete -c sweep -n "not __fish_seen_subcommand_from $cmds" -a status -d 'free space, level, estimate'
complete -c sweep -n "not __fish_seen_subcommand_from $cmds" -a check -d 'evaluate thresholds'
complete -c sweep -n "not __fish_seen_subcommand_from $cmds" -a clean -d 'run the cleanup plan'
complete -c sweep -n "not __fish_seen_subcommand_from $cmds" -a scan -d 'list reclaimable items'
complete -c sweep -n "not __fish_seen_subcommand_from $cmds" -a guard -d 'prevention timers and settings'
complete -c sweep -n "not __fish_seen_subcommand_from $cmds" -a waybar -d 'JSON for waybar'
complete -c sweep -n "not __fish_seen_subcommand_from $cmds" -a config -d 'show or edit config'
complete -c sweep -n "not __fish_seen_subcommand_from $cmds" -a history -d 'past runs'
complete -c sweep -n "not __fish_seen_subcommand_from $cmds" -a doctor -d 'diagnose the setup'
complete -c sweep -n "not __fish_seen_subcommand_from $cmds" -a completion -d 'shell completion'
complete -c sweep -n "not __fish_seen_subcommand_from $cmds" -a version -d 'print version'
complete -c sweep -n "__fish_seen_subcommand_from status" -l json -l waybar
complete -c sweep -n "__fish_seen_subcommand_from check" -l dry-run -l no-wait
complete -c sweep -n "__fish_seen_subcommand_from clean" -l level -x -a "safe deep"
complete -c sweep -n "__fish_seen_subcommand_from clean" -l safe -l deep -l dry-run -l yes -l notify
complete -c sweep -n "__fish_seen_subcommand_from clean" -s y
complete -c sweep -n "__fish_seen_subcommand_from scan" -l json
complete -c sweep -n "__fish_seen_subcommand_from history" -l json
complete -c sweep -n "__fish_seen_subcommand_from history" -l limit -x
complete -c sweep -n "__fish_seen_subcommand_from guard" -a "install uninstall status"
complete -c sweep -n "__fish_seen_subcommand_from guard" -l dry-run -l system -l replace-disk-guard -l json
complete -c sweep -n "__fish_seen_subcommand_from config" -a "path edit init"
complete -c sweep -n "__fish_seen_subcommand_from config" -l force
complete -c sweep -n "__fish_seen_subcommand_from completion" -a "bash zsh fish"
`

func (a *App) cmdCompletion(args []string) error {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprint(a.Out, completionHelp)
		return nil
	}
	if len(args) != 1 {
		return usageError{"usage: sweep completion bash|zsh|fish"}
	}
	switch args[0] {
	case "bash":
		fmt.Fprint(a.Out, bashCompletion)
	case "zsh":
		fmt.Fprint(a.Out, zshCompletion)
	case "fish":
		fmt.Fprint(a.Out, fishCompletion)
	default:
		return usageError{"unknown shell " + args[0] + " (bash, zsh or fish)"}
	}
	return nil
}
