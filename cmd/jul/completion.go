// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"flag"
	"fmt"
	"sort"
	"strings"
)

var completionScripts = map[string]string{
	"bash":       bashCompletion,
	"zsh":        zshCompletion,
	"fish":       fishCompletion,
	"powershell": powershellCompletion,
	"pwsh":       powershellCompletion,
}

func newCompletionFlagSet() *flag.FlagSet {
	return flag.NewFlagSet("completion", flag.ContinueOnError)
}

func cmdCompletion(args []string) int {
	fs := newCompletionFlagSet()
	if code, ok := parseCommandFlags(fs, "completion", args); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fmt.Fprintf(stderr, "usage: jul completion <%s>\n", strings.Join(completionShells(), "|"))
		return 2
	}
	shell := strings.ToLower(fs.Arg(0))
	script, ok := completionScripts[shell]
	if !ok {
		fmt.Fprintf(stderr, "error: unsupported shell %q (want one of: %s)\n", fs.Arg(0), strings.Join(completionShells(), ", "))
		return 2
	}
	fmt.Fprint(stdout, script)
	return 0
}

func completionShells() []string {
	seen := map[string]bool{}
	var out []string
	for name := range completionScripts {
		if name == "pwsh" {
			continue
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

const bashCompletion = `# jul bash completion. Load with:  source <(jul completion bash)
_jul() {
    local cur prev subcmds remote_common
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev=""
    if [ "${COMP_CWORD}" -gt 0 ]; then prev="${COMP_WORDS[COMP_CWORD-1]}"; fi
    subcmds="help serve check route-assert doctor posture waf support-bundle version-key lint fmt run healthcheck import version capabilities completion ask plan diff apply stage status rollback export postcondition diagnostics diagnose propose cache"
    remote_common="--endpoint --profile --token-file --ca-file --client-cert --client-key --timeout --json --verbose -h --help"
    if [ "${COMP_CWORD}" -eq 1 ]; then
        COMPREPLY=( $(compgen -W "${subcmds} -config --config -check --check -version --version -h -help --help" -- "${cur}") ); return 0
    fi
    case "${prev}" in
        -config|--config|-output|--output|-o|--file|--diagnosis-file|--review-file|-settings|--settings|-token-file|--token-file|-ca-file|--ca-file|-client-cert|--client-cert|-client-key|--client-key|-fixtures|--fixtures|-baseline|--baseline|-manifest|--manifest|-out|--out|--report|--input|--root|--include-root|-effective-version-key-file|--effective-version-key-file|-version-key-file|--version-key-file)
            COMPREPLY=( $(compgen -f -- "${cur}") ); return 0 ;;
    esac
    case "${COMP_WORDS[1]}" in
        help)
            if [ "${COMP_CWORD}" -eq 2 ]; then
                COMPREPLY=( $(compgen -W "${subcmds}" -- "${cur}") )
            elif [ "${COMP_CWORD}" -eq 3 ]; then
                case "${COMP_WORDS[2]}" in
                    cache) COMPREPLY=( $(compgen -W "inspect purge" -- "${cur}") ) ;;
                    waf) COMPREPLY=( $(compgen -W "evaluate manifest verify-assets events" -- "${cur}") ) ;;
                    import) COMPREPLY=( $(compgen -W "nginx" -- "${cur}") ) ;;
                    version-key) COMPREPLY=( $(compgen -W "init" -- "${cur}") ) ;;
                    *) COMPREPLY=() ;;
                esac
            else
                COMPREPLY=()
            fi ;;
        cache)
            local cache_purge_flags="${remote_common} --preview --preview-only --operation-id --kind --url --host --uri --prefix --glob --tag --tag-match --route-id --key --all --preview-token --confirm-broad --retry-operation-id --idempotency-key --include-samples --max-scan-entries --operation-timeout-ms"
            if [ "${COMP_CWORD}" -eq 2 ]; then
                COMPREPLY=( $(compgen -W "inspect purge ${cache_purge_flags}" -- "${cur}") )
            elif [ "${COMP_WORDS[2]}" = "inspect" ]; then
                COMPREPLY=( $(compgen -W "${remote_common} --host --url --uri --prefix --glob --tag --route-id --key --cursor --page-size" -- "${cur}") )
            else
                COMPREPLY=( $(compgen -W "${cache_purge_flags}" -- "${cur}") )
            fi ;;
        waf)
            if [ "${COMP_CWORD}" -eq 2 ]; then
                COMPREPLY=( $(compgen -W "evaluate manifest verify-assets events -h --help" -- "${cur}") )
            else
                case "${COMP_WORDS[2]}" in
                    evaluate) COMPREPLY=( $(compgen -W "--config --baseline --fixtures --scope --version-key-file --json --timeout -h --help" -- "${cur}") ) ;;
                    manifest) COMPREPLY=( $(compgen -W "--config --scope --out --version-key-file --json --timeout -h --help" -- "${cur}") ) ;;
                    verify-assets) COMPREPLY=( $(compgen -W "--config --manifest --version-key-file --json --timeout -h --help" -- "${cur}") ) ;;
                    events) COMPREPLY=( $(compgen -W "--url --token --token-file --event-id --outcome --rule-id --route-id --limit --json -h --help" -- "${cur}") ) ;;
                    *) COMPREPLY=() ;;
                esac
            fi ;;
        import)
            if [ "${COMP_CWORD}" -eq 2 ]; then
                COMPREPLY=( $(compgen -W "nginx -h --help" -- "${cur}") )
            elif [[ "${cur}" == -* ]]; then
                COMPREPLY=( $(compgen -W "-o --output --input --strict --assess --report --json --path-style --source-order --follow-includes --root --include-root --max-include-depth --max-include-files --max-include-file-bytes --max-include-total-bytes --max-include-glob-matches -h --help" -- "${cur}") )
            else
                COMPREPLY=( $(compgen -f -- "${cur}") )
            fi ;;
        version-key)
            if [ "${COMP_CWORD}" -eq 2 ]; then
                COMPREPLY=( $(compgen -W "init -h --help" -- "${cur}") )
            else
                COMPREPLY=( $(compgen -W "--file -h --help" -- "${cur}") )
            fi ;;
        completion)
            if [ "${COMP_CWORD}" -eq 2 ]; then
                COMPREPLY=( $(compgen -W "bash zsh fish powershell -h --help" -- "${cur}") )
            else
                COMPREPLY=( $(compgen -W "-h --help" -- "${cur}") )
            fi ;;
        ask) COMPREPLY=( $(compgen -W "--settings -h --help" -- "${cur}") ) ;;
        version|capabilities) COMPREPLY=( $(compgen -W "-json --json -h --help" -- "${cur}") ) ;;
        doctor) COMPREPLY=( $(compgen -W "-config --config -json --json -strict --strict -check-network --check-network -timeout --timeout -per-check-timeout --per-check-timeout -h --help" -- "${cur}") ) ;;
        posture) COMPREPLY=( $(compgen -W "-config --config -json --json -timeout --timeout -h --help" -- "${cur}") ) ;;
        support-bundle) COMPREPLY=( $(compgen -W "-config --config -output --output -json --json -check-network --check-network -include-logs --include-logs -log-tail-bytes --log-tail-bytes -timeout --timeout -per-collector-timeout --per-collector-timeout -max-artifact-bytes --max-artifact-bytes -max-uncompressed-bytes --max-uncompressed-bytes -max-compressed-bytes --max-compressed-bytes -h --help" -- "${cur}") ) ;;
        plan) COMPREPLY=( $(compgen -W "${remote_common} --config --base-version" -- "${cur}") ) ;;
        diff) COMPREPLY=( $(compgen -W "${remote_common} --config --history-id --base-version" -- "${cur}") ) ;;
        status) COMPREPLY=( $(compgen -W "${remote_common} --apply-id" -- "${cur}") ) ;;
        apply) COMPREPLY=( $(compgen -W "${remote_common} --config --base-version --idempotency-key --confirm-admin --cache-cutover --poll-timeout --adopt-external --adopt-mode" -- "${cur}") ) ;;
        stage) COMPREPLY=( $(compgen -W "${remote_common} --config --base-version --idempotency-key --confirm-admin --poll-timeout" -- "${cur}") ) ;;
        rollback) COMPREPLY=( $(compgen -W "${remote_common} --history-id --base-version --diagnosis-serving-version --diagnosis-boot-id --diagnosis-generation --idempotency-key --confirm-admin --cache-cutover --poll-timeout" -- "${cur}") ) ;;
        route-assert) COMPREPLY=( $(compgen -W "--config --fixtures --json -h --help" -- "${cur}") ) ;;
        postcondition) COMPREPLY=( $(compgen -W "${remote_common} --file" -- "${cur}") ) ;;
        export|diagnostics) COMPREPLY=( $(compgen -W "${remote_common}" -- "${cur}") ) ;;
        diagnose) COMPREPLY=( $(compgen -W "${remote_common} --host --path --method --scheme --listen --request-id --intended-target --sent-under-version --sent-under-boot --target-version --target-boot" -- "${cur}") ) ;;
        propose) COMPREPLY=( $(compgen -W "${remote_common} --diagnosis-file --review-file --export" -- "${cur}") ) ;;
        *) COMPREPLY=( $(compgen -f -- "${cur}") ) ;;
    esac
}
complete -F _jul jul
`

const zshCompletion = `#compdef jul
# jul zsh completion. Load with:  source <(jul completion zsh)
_jul() {
    local -a subcmds remote_common
    subcmds=(help serve check route-assert doctor posture waf support-bundle version-key lint fmt run healthcheck import version capabilities completion ask plan diff apply stage status rollback export postcondition diagnostics diagnose propose cache)
    remote_common=(--endpoint --profile --token-file --ca-file --client-cert --client-key --timeout --json --verbose -h --help)
    if (( CURRENT == 2 )); then _describe -t commands 'jul command' subcmds; return; fi
    case ${words[CURRENT-1]} in
        -config|--config|-output|--output|-o|--file|--diagnosis-file|--review-file|-settings|--settings|-token-file|--token-file|-ca-file|--ca-file|-client-cert|--client-cert|-client-key|--client-key|-fixtures|--fixtures|-baseline|--baseline|-manifest|--manifest|-out|--out|--report|--input|--root|--include-root|-effective-version-key-file|--effective-version-key-file|-version-key-file|--version-key-file)
            _files; return ;;
    esac
    case ${words[2]} in
        help)
            if (( CURRENT == 3 )); then
                compadd -- $subcmds
            elif (( CURRENT == 4 )); then
                case ${words[3]} in
                    cache) compadd -- inspect purge ;;
                    waf) compadd -- evaluate manifest verify-assets events ;;
                    import) compadd -- nginx ;;
                    version-key) compadd -- init ;;
                esac
            fi ;;
        cache)
            local -a cache_purge_flags
            cache_purge_flags=($remote_common --preview --preview-only --operation-id --kind --url --host --uri --prefix --glob --tag --tag-match --route-id --key --all --preview-token --confirm-broad --retry-operation-id --idempotency-key --include-samples --max-scan-entries --operation-timeout-ms)
            if (( CURRENT == 3 )); then
                compadd -- inspect purge $cache_purge_flags
            elif [[ ${words[3]} == inspect ]]; then
                compadd -- $remote_common --host --url --uri --prefix --glob --tag --route-id --key --cursor --page-size
            else
                compadd -- $cache_purge_flags
            fi ;;
        waf)
            if (( CURRENT == 3 )); then
                compadd -- evaluate manifest verify-assets events -h --help
            else
                case ${words[3]} in
                    evaluate) compadd -- --config --baseline --fixtures --scope --version-key-file --json --timeout -h --help ;;
                    manifest) compadd -- --config --scope --out --version-key-file --json --timeout -h --help ;;
                    verify-assets) compadd -- --config --manifest --version-key-file --json --timeout -h --help ;;
                    events) compadd -- --url --token --token-file --event-id --outcome --rule-id --route-id --limit --json -h --help ;;
                esac
            fi ;;
        import)
            if (( CURRENT == 3 )); then compadd -- nginx -h --help
            elif [[ ${words[CURRENT]} == -* ]]; then compadd -- -o --output --input --strict --assess --report --json --path-style --source-order --follow-includes --root --include-root --max-include-depth --max-include-files --max-include-file-bytes --max-include-total-bytes --max-include-glob-matches -h --help
            else _files
            fi ;;
        version-key)
            if (( CURRENT == 3 )); then compadd -- init -h --help
            else compadd -- --file -h --help
            fi ;;
        completion) if (( CURRENT == 3 )); then compadd -- bash zsh fish powershell -h --help; else compadd -- -h --help; fi ;;
        ask) compadd -- --settings -h --help ;;
        version|capabilities) compadd -- -json --json -h --help ;;
        doctor) compadd -- -config --config -json --json -strict --strict -check-network --check-network -timeout --timeout -per-check-timeout --per-check-timeout -h --help ;;
        posture) compadd -- -config --config -json --json -timeout --timeout -h --help ;;
        support-bundle) compadd -- -config --config -output --output -json --json -check-network --check-network -include-logs --include-logs -log-tail-bytes --log-tail-bytes -timeout --timeout -per-collector-timeout --per-collector-timeout -max-artifact-bytes --max-artifact-bytes -max-uncompressed-bytes --max-uncompressed-bytes -max-compressed-bytes --max-compressed-bytes -h --help ;;
        route-assert) compadd -- --config --fixtures --json -h --help ;;
        plan) compadd -- $remote_common --config --base-version ;;
        diff) compadd -- $remote_common --config --history-id --base-version ;;
        status) compadd -- $remote_common --apply-id ;;
        apply) compadd -- $remote_common --config --base-version --idempotency-key --confirm-admin --cache-cutover --poll-timeout --adopt-external --adopt-mode ;;
        stage) compadd -- $remote_common --config --base-version --idempotency-key --confirm-admin --poll-timeout ;;
        rollback) compadd -- $remote_common --history-id --base-version --diagnosis-serving-version --diagnosis-boot-id --diagnosis-generation --idempotency-key --confirm-admin --cache-cutover --poll-timeout ;;
        postcondition) compadd -- $remote_common --file ;;
        export|diagnostics) compadd -- $remote_common ;;
        diagnose) compadd -- $remote_common --host --path --method --scheme --listen --request-id --intended-target --sent-under-version --sent-under-boot --target-version --target-boot ;;
        propose) compadd -- $remote_common --diagnosis-file --review-file --export ;;
        *) _files ;;
    esac
}
compdef _jul jul
`

const fishCompletion = `# jul fish completion. Load with:  jul completion fish | source
complete -c jul -f
complete -c jul -n __fish_use_subcommand -a help -d 'Show command overview or focused command help'
complete -c jul -n __fish_use_subcommand -a serve -d 'Run the server (explicit form)'
complete -c jul -n __fish_use_subcommand -a check -d 'Structural and stateless runtime preflight'
complete -c jul -n __fish_use_subcommand -a route-assert -d 'Test routing against an explicit candidate offline'
complete -c jul -n __fish_use_subcommand -a doctor -d 'Run deterministic read-only diagnostics'
complete -c jul -n __fish_use_subcommand -a posture -d 'Evaluate the 7-area gateway security posture'
complete -c jul -n __fish_use_subcommand -a waf -d 'Evaluate WAF policies, manifests, assets, or events'
complete -c jul -n __fish_use_subcommand -a support-bundle -d 'Write a bounded secret-safe local archive'
complete -c jul -n __fish_use_subcommand -a version-key -d 'Initialize the private effective-version key'
complete -c jul -n __fish_use_subcommand -a lint -d 'Validate and report best-practice warnings'
complete -c jul -n __fish_use_subcommand -a fmt -d 'Rewrite the config in canonical TOML'
complete -c jul -n __fish_use_subcommand -a run -d 'Run a zero-config server'
complete -c jul -n __fish_use_subcommand -a healthcheck -d 'Probe the admin health endpoint'
complete -c jul -n __fish_use_subcommand -a import -d 'Translate an NGINX config'
complete -c jul -n __fish_use_subcommand -a version -d 'Print version and build metadata'
complete -c jul -n __fish_use_subcommand -a ask -d 'Ask release-aware documentation questions'
complete -c jul -n __fish_use_subcommand -a capabilities -d 'Report compiled features and exit-code contract'
complete -c jul -n __fish_use_subcommand -a completion -d 'Generate a shell completion script'
complete -c jul -n __fish_use_subcommand -a plan -d 'Assess a candidate against a remote Jul server'
complete -c jul -n __fish_use_subcommand -a diff -d 'Show server-authoritative candidate or history diff'
complete -c jul -n __fish_use_subcommand -a apply -d 'Apply a reviewed candidate live through /api/v1'
complete -c jul -n __fish_use_subcommand -a stage -d 'Stage a complete candidate for restart convergence'
complete -c jul -n __fish_use_subcommand -a status -d 'Show remote configuration/control-plane status'
complete -c jul -n __fish_use_subcommand -a rollback -d 'Preview and roll back to a history revision'
complete -c jul -n __fish_use_subcommand -a export -d 'Export the redacted remote configuration projection'
complete -c jul -n __fish_use_subcommand -a postcondition -d 'Evaluate a sharing postcondition against live state'
complete -c jul -n __fish_use_subcommand -a diagnostics -d 'Show reduced remote diagnostics (status + capabilities)'
complete -c jul -n __fish_use_subcommand -a diagnose -d 'Explain one request against serving routes and access-log evidence'
complete -c jul -n __fish_use_subcommand -a propose -d 'Review or export the fixed S1 route-correction patch'
complete -c jul -n __fish_use_subcommand -a cache -d 'Inspect or purge scoped response-cache entries'
complete -c jul -n '__fish_seen_subcommand_from help; and test (count (commandline -opc)) -eq 2' -a 'help serve check route-assert doctor posture waf support-bundle version-key lint fmt run healthcheck import version capabilities completion ask plan diff apply stage status rollback export postcondition diagnostics diagnose propose cache'
complete -c jul -n '__fish_seen_subcommand_from help; and test (count (commandline -opc)) -eq 3; and __fish_seen_subcommand_from cache' -a 'inspect purge'
complete -c jul -n '__fish_seen_subcommand_from help; and test (count (commandline -opc)) -eq 3; and __fish_seen_subcommand_from waf' -a 'evaluate manifest verify-assets events'
complete -c jul -n '__fish_seen_subcommand_from help; and test (count (commandline -opc)) -eq 3; and __fish_seen_subcommand_from import' -a 'nginx'
complete -c jul -n '__fish_seen_subcommand_from help; and test (count (commandline -opc)) -eq 3; and __fish_seen_subcommand_from version-key' -a 'init'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from cache; and not __fish_seen_subcommand_from inspect purge' -a 'inspect purge'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from waf; and not __fish_seen_subcommand_from evaluate manifest verify-assets events' -a 'evaluate manifest verify-assets events'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from import; and not __fish_seen_subcommand_from nginx' -a 'nginx'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from version-key; and not __fish_seen_subcommand_from init' -a 'init'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from completion; and test (count (commandline -opc)) -eq 2' -a 'bash zsh fish powershell'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from ask' -l settings -r -d 'Private operator-local Ask Jul settings file'
complete -c jul -n 'not __fish_seen_subcommand_from help' -s h -l help -d 'Show help and exit'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from version capabilities' -l json -d 'Emit JSON'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from doctor' -l config -r -d 'Configuration file'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from doctor' -l json -d 'Emit JSON'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from doctor' -l strict -d 'Fail on warnings'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from doctor' -l check-network -d 'Enable network-capable checks'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from route-assert' -l config -Fr -d 'Candidate TOML file'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from route-assert' -l fixtures -Fr -d 'TOML assertion suite'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from route-assert' -l json -d 'Emit stable JSON results'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from support-bundle' -l config -r -d 'Configuration file'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from support-bundle' -l output -r -d 'Output archive'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from support-bundle' -l json -d 'Emit JSON status'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from support-bundle' -l include-logs -d 'Include bounded configured access-log tail'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from support-bundle' -l check-network -d 'Enable network-capable doctor checks'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from plan diff apply stage status rollback export postcondition diagnostics diagnose propose cache' -l endpoint -r -d 'Remote Jul admin endpoint'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from plan diff apply stage status rollback export postcondition diagnostics diagnose propose cache' -l profile -r -d 'Named connection profile'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from plan diff apply stage status rollback export postcondition diagnostics diagnose propose cache' -l token-file -r -d 'Bearer token file (never the token value)'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from plan diff apply stage status rollback export postcondition diagnostics diagnose propose cache' -l ca-file -r -d 'Additional CA bundle'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from plan diff apply stage status rollback export postcondition diagnostics diagnose propose cache' -l client-cert -r -d 'mTLS client certificate'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from plan diff apply stage status rollback export postcondition diagnostics diagnose propose cache' -l client-key -r -d 'mTLS client key'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from plan diff apply stage status rollback export postcondition diagnostics diagnose propose cache' -l json -d 'Emit exactly one JSON object'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from plan diff apply stage status rollback export postcondition diagnostics diagnose propose cache' -l verbose -d 'Show bounded non-secret diagnostics'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from cache' -l host -r -d 'Target host authority'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from cache' -l url -r -d 'Exact URL'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from cache' -l prefix -r -d 'Segment-bounded path prefix'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from cache' -l glob -r -d 'Anchored path glob'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from cache' -l tag -r -d 'Grouping tag'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from cache' -l route-id -r -d 'Configured route identity'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from cache; and not __fish_seen_subcommand_from inspect' -l preview -d 'Preview cache invalidation without mutating state'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from cache; and not __fish_seen_subcommand_from inspect' -l all -d 'Purge the entire node cache'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from cache; and not __fish_seen_subcommand_from inspect' -l confirm-broad -d 'Confirm a broad cache purge'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from plan diff apply stage' -l config -r -d 'Candidate TOML file'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from apply stage rollback' -l idempotency-key -r -d 'Stable job-scoped idempotency key'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from status' -l apply-id -r -d 'Managed transaction id'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from rollback diff' -l history-id -r -d 'Configuration history id'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from propose' -l diagnosis-file -r -d 'jul.diagnosis.v1 finding JSON'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from propose' -l review-file -r -d 'Saved jul propose --json review'
complete -c jul -n 'not __fish_seen_subcommand_from help; and __fish_seen_subcommand_from propose' -l export -d 'Revalidate and print typed patch handoff'
`

const powershellCompletion = `# jul PowerShell completion. Load with:  jul completion powershell | Out-String | Invoke-Expression
Register-ArgumentCompleter -Native -CommandName jul -ScriptBlock {
    param($wordToComplete, $commandAst, $cursorPosition)
    $verbs = @('help','serve','check','route-assert','doctor','posture','waf','support-bundle','version-key','lint','fmt','run','healthcheck','import','version','capabilities','completion','ask','plan','diff','apply','stage','status','rollback','export','postcondition','diagnostics','diagnose','propose','cache')
    $elements = $commandAst.CommandElements
    $tokenCount = $elements.Count
    if ($wordToComplete -ne '') { $tokenCount = $tokenCount - 1 }
    if ($tokenCount -le 1) {
        $verbs | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object { [System.Management.Automation.CompletionResult]::new($_, $_, 'ParameterValue', $_) }
        return
    }
    $argVal = { param($e) if ($e -is [System.Management.Automation.Language.StringConstantExpressionAst]) { $e.Value } else { $e.ToString() } }
    $sub = & $argVal $elements[1]
    $remote = @('--endpoint','--profile','--token-file','--ca-file','--client-cert','--client-key','--timeout','--json','--verbose','-h','--help')
    $candidates = switch ($sub) {
        'route-assert' { @('--config','--fixtures','--json','-h','--help') }
        'help' {
            if ($tokenCount -eq 2) { $verbs }
            elseif ($tokenCount -eq 3) {
                switch (& $argVal $elements[2]) {
                    'cache' { @('inspect','purge') }
                    'waf' { @('evaluate','manifest','verify-assets','events') }
                    'import' { @('nginx') }
                    'version-key' { @('init') }
                    default { @() }
                }
            } else { @() }
        }
        'cache' {
            $purgeFlags = $remote + @('--preview','--preview-only','--operation-id','--kind','--url','--host','--uri','--prefix','--glob','--tag','--tag-match','--route-id','--key','--all','--preview-token','--confirm-broad','--retry-operation-id','--idempotency-key','--include-samples','--max-scan-entries','--operation-timeout-ms')
            if ($tokenCount -eq 2) { @('inspect','purge') + $purgeFlags }
            elseif ((& $argVal $elements[2]) -eq 'inspect') { $remote + @('--host','--url','--uri','--prefix','--glob','--tag','--route-id','--key','--cursor','--page-size') }
            else { $purgeFlags }
        }
        'waf' {
            if ($tokenCount -eq 2) { @('evaluate','manifest','verify-assets','events') }
            else {
                switch (& $argVal $elements[2]) {
                    'evaluate' { @('--config','--baseline','--fixtures','--scope','--version-key-file','--json','--timeout','-h','--help') }
                    'manifest' { @('--config','--scope','--out','--version-key-file','--json','--timeout','-h','--help') }
                    'verify-assets' { @('--config','--manifest','--version-key-file','--json','--timeout','-h','--help') }
                    'events' { @('--url','--token','--token-file','--event-id','--outcome','--rule-id','--route-id','--limit','--json','-h','--help') }
                    default { @() }
                }
            }
        }
        'import' {
            if ($tokenCount -eq 2) { @('nginx') }
            else { @('-o','--output','--input','--strict','--assess','--report','--json','--path-style','--source-order','--follow-includes','--root','--include-root','--max-include-depth','--max-include-files','--max-include-file-bytes','--max-include-total-bytes','--max-include-glob-matches','-h','--help') }
        }
        'version-key' {
            if ($tokenCount -eq 2) { @('init') } else { @('--file','-h','--help') }
        }
        'completion' { if ($tokenCount -eq 2) { @('bash','zsh','fish','powershell','-h','--help') } else { @('-h','--help') } }
        'ask' { @('--settings','-h','--help') }
        'version' { @('-json','--json','-h','--help') }
        'capabilities' { @('-json','--json','-h','--help') }
        'doctor' { @('-config','--config','-json','--json','-strict','--strict','-check-network','--check-network','-timeout','--timeout','-per-check-timeout','--per-check-timeout','-h','--help') }
        'posture' { @('-config','--config','-json','--json','-timeout','--timeout','-h','--help') }
        'support-bundle' { @('-config','--config','-output','--output','-json','--json','-check-network','--check-network','-include-logs','--include-logs','-log-tail-bytes','--log-tail-bytes','-timeout','--timeout','-per-collector-timeout','--per-collector-timeout','-max-artifact-bytes','--max-artifact-bytes','-max-uncompressed-bytes','--max-uncompressed-bytes','-max-compressed-bytes','--max-compressed-bytes','-h','--help') }
        'plan' { $remote + @('--config','--base-version') }
        'diff' { $remote + @('--config','--history-id','--base-version') }
        'status' { $remote + @('--apply-id') }
        'apply' { $remote + @('--config','--base-version','--idempotency-key','--confirm-admin','--cache-cutover','--poll-timeout','--adopt-external','--adopt-mode') }
        'stage' { $remote + @('--config','--base-version','--idempotency-key','--confirm-admin','--poll-timeout') }
        'rollback' { $remote + @('--history-id','--base-version','--diagnosis-serving-version','--diagnosis-boot-id','--diagnosis-generation','--idempotency-key','--confirm-admin','--cache-cutover','--poll-timeout') }
        'postcondition' { $remote + @('--file') }
        'export' { $remote }
        'diagnostics' { $remote }
        'diagnose' { $remote + @('--host','--path','--method','--scheme','--listen','--request-id','--intended-target','--sent-under-version','--sent-under-boot','--target-version','--target-boot') }
        'propose' { $remote + @('--diagnosis-file','--review-file','--export') }
        default { @() }
    }
    $candidates | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object { [System.Management.Automation.CompletionResult]::new($_, $_, 'ParameterValue', $_) }
}
`
