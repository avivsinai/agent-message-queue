package gate

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"unicode"
)

func classify(policy Policy, facts Facts) (match, error) {
	var matches []match
	if policy.defaultsEnabled() {
		if command, ok, err := bashCommand(facts); err != nil {
			return match{}, err
		} else if ok {
			directoryChanges := 0
			for _, words := range splitCommands(command) {
				matches = append(matches, classifyWords(words, policy, facts, &directoryChanges)...)
			}
		}
		if externalWrite(facts.ToolName) {
			matches = append(matches, match{"external_message", facts.ToolName})
		}
		if configWrite, err := gitConfigWrite(facts); err != nil {
			return match{}, err
		} else if configWrite {
			matches = append(matches, match{"repository_routing_change", facts.ToolName})
		}
		if deletionCall(facts) {
			outside, err := deletionOutside(facts)
			if err != nil {
				return match{}, err
			}
			if outside {
				matches = append(matches, match{"file_delete_outside_worktree", facts.ToolName})
			}
		}
	}
	for _, rule := range policy.Rules {
		matched := toolMatch(rule.Tool, facts.ToolName) || strings.EqualFold(rule.Tool, facts.ToolName)
		if command, ok, _ := bashCommand(facts); ok && rule.CommandPrefix != "" {
			matched = command == rule.CommandPrefix || strings.HasPrefix(command, rule.CommandPrefix+" ")
		}
		if matched {
			matches = append(matches, match{"custom_rule", facts.ToolName})
		}
	}
	if len(matches) == 0 {
		return match{}, nil
	}
	var actions, targets []string
	for _, item := range matches {
		actions = appendUnique(actions, item.action)
		targets = appendUnique(targets, item.target)
	}
	return match{strings.Join(actions, ","), strings.Join(targets, ",")}, nil
}

func bashCommand(facts Facts) (string, bool, error) {
	if !strings.EqualFold(facts.ToolName, "bash") {
		return "", false, nil
	}
	var input struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(facts.ToolInput, &input); err != nil || input.Command == "" {
		return "", true, errors.New("bash tool_input requires a nonempty command string")
	}
	return input.Command, true, nil
}

func classifyWords(words []string, policy Policy, facts Facts, directoryChanges *int) []match {
	return classifyWordsAtDepth(words, policy, facts, 0, directoryChanges)
}

func classifyWordsAtDepth(words []string, policy Policy, facts Facts, depth int, directoryChanges *int) []match {
	if len(words) == 0 {
		return nil
	}
	var out []match
	for _, word := range words {
		if strings.Contains(word, opaqueCommand) || strings.Contains(word, opaqueBacktick) {
			out = append(out, match{"unverified_shell", words[0]})
			break
		}
	}
	direct := func(words []string) {
		part, known := commandArgs(words)
		if !known {
			out = append(out, match{"unverified_shell", words[0]})
			return
		}
		if len(part) == 0 {
			return
		}
		if parameterExpansion(part[:1]) || strings.Contains(part[0], opaqueArgument) {
			out = append(out, match{"unverified_shell", part[0]})
		}
		part = append([]string{program(part[0])}, part[1:]...)
		switch part[0] {
		case "gh", "glab":
			out = append(out, forge(part)...)
		case "git":
			command := parseGit(part)
			if unverifiedGitContext(command) || unknownGitCommand(command) || unverifiedGitExecution(command) {
				out = append(out, match{"unverified_git_context", "git"})
			}
			out = append(out, gitRoutingChanges(command)...)
			if push, target := gitPush(command, policy, facts); target != "" {
				out = append(out, match{push, target})
			}
			if command.name == "branch" && branchDelete(command.args, facts) {
				out = append(out, match{"branch_delete_outside_worktree", "git branch"})
			}
			if command.name == "rm" {
				if relativeDeletionAfterDirectoryChange(command.args, *directoryChanges) {
					out = append(out, match{"file_delete_outside_worktree", "git rm"})
				} else if outside, err := deletionPaths(command.args, facts); err != nil || outside {
					out = append(out, match{"file_delete_outside_worktree", "git rm"})
				}
			}
		case "rm", "unlink":
			if parameterExpansion(part[1:]) {
				out = append(out, match{"unverified_shell", part[0]})
			}
			if relativeDeletionAfterDirectoryChange(part[1:], *directoryChanges) {
				out = append(out, match{"file_delete_outside_worktree", part[0]})
			} else if outside, err := deletionPaths(part[1:], facts); err != nil || outside {
				out = append(out, match{"file_delete_outside_worktree", part[0]})
			}
		case "curl", "wget":
			if parameterExpansion(part[1:]) {
				out = append(out, match{"unverified_shell", part[0]})
			}
			if externalCommand(part) {
				out = append(out, match{"external_message", part[0]})
			}
		case "make":
			if streamedMakefile(part) || containsGatedProgram(part[1:]) {
				out = append(out, match{"unverified_shell", part[0]})
			}
		case "echo", "printf", "grep":
			// These forms consume their arguments as data. Command
			// substitutions are still classified separately as commands.
		case "rg":
			for _, arg := range part[1:] {
				if arg == "--pre" || strings.HasPrefix(arg, "--pre=") || arg == "--hostname-bin" || strings.HasPrefix(arg, "--hostname-bin=") {
					if containsGatedProgram(part[1:]) {
						out = append(out, match{"unverified_shell", part[0]})
					}
					break
				}
			}
		case "cd", "pushd":
			operand, hasOperand := directoryOperand(part)
			*directoryChanges++
			if !hasOperand || operand == "-" || part[0] == "pushd" && strings.HasPrefix(operand, "+") || *directoryChanges > 1 && !filepath.IsAbs(operand) || outsideDirectory(operand, facts) {
				out = append(out, match{"unverified_shell", part[0]})
			}
		case "eval":
			for _, arg := range part[1:] {
				if strings.Contains(arg, "$") || strings.Contains(arg, opaqueExpansion) {
					out = append(out, match{"unverified_shell", part[0]})
					break
				}
			}
			out = append(out, classifyInline(strings.Join(part[1:], " "), part[0], depth, policy, facts, directoryChanges)...)
		case "sh", "bash", "dash", "zsh", "fish", "ksh", "python", "python2", "python3", "pypy", "ruby", "perl", "node", "deno", "bun", "source", ".":
			if parameterExpansion(part[1:]) {
				out = append(out, match{"unverified_shell", part[0]})
			}
			payloads, hasCode := inlineScripts(part)
			if !hasCode && nonFileCodeInput(part) {
				out = append(out, match{"unverified_shell", part[0]})
			}
			var nested []match
			for _, script := range payloads {
				nested = append(nested, classifyInline(script, part[0], depth, policy, facts, directoryChanges)...)
			}
			out = append(out, nested...)
			if hasCode && len(nested) == 0 && relevantText(strings.Join(payloads, "\n")) {
				out = append(out, match{"unverified_shell", part[0]})
			}
		default:
			if containsGatedProgram(part[1:]) {
				out = append(out, match{"unverified_shell", part[0]})
			}
		}
	}
	seen := 0
	for index, word := range words {
		for start := 0; start < len(word); {
			marker := strings.Index(word[start:], opaqueCommand)
			if marker < 0 {
				break
			}
			start += marker
			seen++
			if seen > maxOpaqueCommands {
				return append(out, match{"unverified_shell", words[0]})
			}
			part := append([]string{word[start+len(opaqueCommand):]}, words[index+1:]...)
			if len(part) > 0 && strings.ContainsAny(part[0], " \t\r\n") {
				part = append(strings.Fields(part[0]), part[1:]...)
			}
			if len(part) > 0 && part[0] == "" {
				part = part[1:]
			}
			if len(part) > 0 {
				direct(part)
			}
			start += len(opaqueCommand)
		}
	}
	direct(words)
	return out
}

const maxInlineNesting = 4

// classifyInline inspects inline code, never a script file. Code it cannot
// confidently parse asks; deeper nesting asks instead of recursing without
// a bound.
func classifyInline(script, tool string, depth int, policy Policy, facts Facts, directoryChanges *int) []match {
	if depth >= maxInlineNesting || strings.Contains(script, opaqueArgument) {
		return []match{{"unverified_shell", tool}}
	}
	var out []match
	for _, words := range splitCommands(script) {
		out = append(out, classifyWordsAtDepth(words, policy, facts, depth+1, directoryChanges)...)
	}
	return out
}

func inlineScripts(words []string) ([]string, bool) {
	shell := false
	print := false
	codeC := false
	switch program(words[0]) {
	case "sh", "bash", "dash", "zsh", "fish", "ksh":
		shell = true
	case "node":
		print = true
	case "python", "python2", "python3", "pypy":
		codeC = true
	}
	var out []string
	hasCode := false
	for index := 1; index < len(words); index++ {
		word := words[index]
		if word == "--" {
			break
		}
		flag := ""
		if shell && strings.HasPrefix(word, "-") && !strings.HasPrefix(word, "--") {
			if offset := strings.IndexRune(word[1:], 'c'); offset >= 0 {
				word = word[offset+2:]
			} else {
				continue
			}
		} else {
			candidates := []string{"-e", "--eval", "-E", "-p", "--print"}
			if codeC {
				candidates = append(candidates, "-c")
			}
			for _, candidate := range candidates {
				if word == candidate || strings.HasPrefix(word, candidate+"=") || candidate != "--eval" && candidate != "--print" && strings.HasPrefix(word, candidate) {
					if candidate == "-p" && !print {
						continue
					}
					flag = candidate
					word = strings.TrimPrefix(strings.TrimPrefix(word, candidate), "=")
					break
				}
			}
			if flag == "" {
				continue
			}
		}
		hasCode = true
		if word != "" {
			out = append(out, word)
			continue
		}
		if index+1 < len(words) {
			index++
			out = append(out, words[index])
			continue
		}
		return out, true
	}
	return out, hasCode
}

type gitCommand struct {
	name        string
	args        []string
	globalsSafe bool
}

// parseGit accepts only global options that cannot change repository
// selection, configuration, or executable routing. Every Git operation
// consumes the same parsed command instead of guessing where its verb lies.
func parseGit(words []string) gitCommand {
	command := gitCommand{globalsSafe: true}
	for index := 1; index < len(words); index++ {
		word := words[index]
		if !strings.HasPrefix(word, "-") {
			command.name, command.args = word, words[index+1:]
			return command
		}
		switch word {
		case "-P", "--no-pager":
			continue
		case "--help", "--version":
			return gitCommand{name: "help", globalsSafe: true}
		default:
			command.globalsSafe = false
			return command
		}
	}
	return command
}

func unverifiedGitContext(command gitCommand) bool {
	return !command.globalsSafe
}

func envSplitOperands(words []string) ([]string, bool, bool) {
	if len(words) < 2 {
		return nil, false, true
	}
	flag, value, next := words[1], "", 0
	switch {
	case flag == "-S" || flag == "--split-string":
		if len(words) < 3 {
			return nil, true, false
		}
		value, next = words[2], 3
	case strings.HasPrefix(flag, "-S") && len(flag) > 2:
		value, next = flag[2:], 2
	case strings.HasPrefix(flag, "--split-string="):
		value = strings.TrimPrefix(flag, "--split-string=")
		next = 2
	default:
		return nil, false, true
	}
	body := splitCommands(value)
	// SHORTCUT: accept one command group. Preserve punctuation roles before
	// accepting more; ambiguous groups stay unverified.
	if len(body) != 1 || len(body[0]) == 0 {
		return nil, true, false
	}
	rewritten := append([]string{}, body[0]...)
	rewritten = append(rewritten, words[next:]...)
	return rewritten, true, true
}

func expansionMarker(input []rune, index int) string {
	if index+1 < len(input) && input[index+1] == '(' {
		return opaqueCommand
	}
	return opaqueExpansion
}

// commandArgs skips only well-known wrapper positions. Unknown wrapper
// syntax stays unverified; an argument that names a program is not a command.
func commandArgs(words []string) ([]string, bool) {
	assignment := func(word string) bool {
		name, _, found := strings.Cut(word, "=")
		if !found || name == "" || !strings.ContainsAny(name[:1], "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz_") {
			return false
		}
		for _, char := range name[1:] {
			if !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_", char) {
				return false
			}
		}
		return true
	}
	for len(words) > 0 {
		if assignment(words[0]) {
			_, value, _ := strings.Cut(words[0], "=")
			if strings.HasPrefix(words[0], "GIT_") || strings.HasPrefix(words[0], "CDPATH=") || containsGatedProgram([]string{value}) {
				return nil, false
			}
			words = words[1:]
			continue
		}
		wrapper := program(words[0])
		switch wrapper {
		case "if", "then", "elif", "while", "until", "do", "else", "!":
			words = words[1:]
			continue
		case "env":
			if rewritten, found, valid := envSplitOperands(words); found {
				if !valid {
					return nil, false
				}
				words = rewritten
				continue
			}
		case "sudo", "command", "builtin", "nohup", "time", "exec", "timeout", "nice", "ionice", "stdbuf":
		case "xargs":
			return nil, false
		default:
			return words, true
		}
		words = words[1:]
		for len(words) > 0 && strings.HasPrefix(words[0], "-") {
			flag := words[0]
			if flag == "--" {
				words = words[1:]
				break
			}
			if flag == "--help" || flag == "--version" || wrapper == "command" && (flag == "-v" || flag == "-V") {
				return nil, true
			}
			if flag == "-C" || flag == "--chdir" || strings.HasPrefix(flag, "--chdir=") || flag == "-D" || flag == "--chroot" || flag == "-R" {
				return nil, false
			}
			words = words[1:]
			operand := wrapper == "env" && (flag == "-u" || flag == "--unset") ||
				wrapper == "time" && (flag == "-f" || flag == "--format" || flag == "-o" || flag == "--output") ||
				wrapper == "sudo" && (flag == "-u" || flag == "--user" || flag == "-g" || flag == "--group" || flag == "-h" || flag == "--host" || flag == "-p" || flag == "--prompt" || flag == "--close-from" || flag == "-T") ||
				wrapper == "exec" && flag == "-a" ||
				wrapper == "nice" && (flag == "-n" || flag == "--adjustment") ||
				wrapper == "ionice" && (flag == "-c" || flag == "--class" || flag == "-n" || flag == "--classdata") ||
				wrapper == "stdbuf" && (flag == "-i" || flag == "--input" || flag == "-o" || flag == "--output" || flag == "-e" || flag == "--error") ||
				wrapper == "timeout" && (flag == "-k" || flag == "--kill-after" || flag == "-s" || flag == "--signal")
			if operand {
				if len(words) == 0 {
					return nil, false
				}
				words = words[1:]
			} else if !strings.Contains(flag, "=") && strings.HasPrefix(flag, "--") {
				return nil, false
			}
		}
		if wrapper == "timeout" {
			if len(words) == 0 {
				return nil, true
			}
			if !timeoutDuration(words[0]) {
				return nil, false
			}
			words = words[1:]
		}
	}
	return words, true
}

func timeoutDuration(word string) bool {
	if word == "" {
		return false
	}
	if strings.ContainsRune("smhd", rune(word[len(word)-1])) {
		word = word[:len(word)-1]
	}
	if word == "" {
		return false
	}
	dots := 0
	for _, char := range word {
		if char == '.' {
			dots++
			continue
		}
		if char < '0' || char > '9' {
			return false
		}
	}
	return dots <= 1 && !strings.HasPrefix(word, ".") && !strings.HasSuffix(word, ".")
}

func program(word string) string {
	word = strings.ToLower(filepath.Base(strings.ReplaceAll(word, "\\", "/")))
	return strings.TrimSuffix(word, ".exe")
}

func forgeAPI(words []string) []match {
	methodSet, safeMethod, data := false, true, false
	for index := 2; index < len(words); index++ {
		word := words[index]
		method, hasMethod := "", false
		switch {
		case word == "-X" || word == "--method":
			hasMethod = true
			if index+1 < len(words) {
				index++
				method = words[index]
			}
		case strings.HasPrefix(word, "--method="):
			hasMethod, method = true, strings.TrimPrefix(word, "--method=")
		case strings.HasPrefix(word, "-X"):
			hasMethod, method = true, strings.TrimPrefix(word, "-X")
		case word == "-f" || word == "-F" || word == "--field" || word == "--raw-field" || word == "--input",
			!strings.HasPrefix(word, "--") && (strings.HasPrefix(word, "-f") || strings.HasPrefix(word, "-F")),
			strings.HasPrefix(word, "--field=") || strings.HasPrefix(word, "--raw-field=") || strings.HasPrefix(word, "--input="):
			data = true
		}
		if hasMethod {
			methodSet = true
			switch strings.ToUpper(method) {
			case "GET", "HEAD", "OPTIONS":
			default:
				safeMethod = false
			}
		}
	}
	if methodSet && safeMethod {
		return nil
	}
	if data || methodSet {
		return []match{{"forge_write_api", words[0] + " api"}}
	}
	return nil
}

func knownGhCommand(command string) bool {
	switch command {
	case "api", "alias", "attestation", "auth", "browse", "cache", "codespace",
		"completion", "config", "extension", "gist", "help", "issue", "label", "pr", "project",
		"release", "repo", "ruleset", "run", "search", "secret", "status", "variable", "version", "workflow",
		"-h", "--help", "--version":
		return true
	}
	return false
}

func forge(words []string) []match {
	if len(words) < 2 {
		return nil
	}
	target := strings.Join(words[:min(3, len(words))], " ")
	unit, noun := words[0], words[1]
	if unit == "gh" {
		if !knownGhCommand(noun) {
			return []match{{"repository_routing_change", target}}
		}
		if len(words) >= 3 && (noun == "alias" && (words[2] == "set" || words[2] == "import") || noun == "extension" && words[2] == "install") {
			return []match{{"repository_routing_change", target}}
		}
	}
	if len(words) < 3 {
		return nil
	}
	if words[1] == "api" {
		return forgeAPI(words)
	}
	verb := words[2]
	if unit == "gh" && noun == "pr" && (verb == "merge" || verb == "close" || verb == "reopen") {
		return []match{{"pr_" + verb, target}}
	}
	if unit == "glab" && noun == "mr" && (verb == "merge" || verb == "approve" || verb == "close" || verb == "reopen") {
		return []match{{"mr_" + verb, target}}
	}
	if noun == "pr" && verb == "review" {
		for _, word := range words[3:] {
			if word == "--approve" || word == "-a" || strings.HasPrefix(word, "-a") && !strings.HasPrefix(word, "--") {
				return []match{{"pr_approve", target}}
			}
		}
	}
	if noun == "pr" && verb == "comment" || noun == "issue" && verb == "comment" {
		return []match{{"external_message", target}}
	}
	if noun == "release" {
		switch verb {
		case "create", "delete", "edit", "upload", "delete-asset":
			return []match{{"release_" + verb, target}}
		}
	}
	return nil
}

func unverifiedGitExecution(command gitCommand) bool {
	if !command.globalsSafe {
		return false
	}
	executes := command.name == "rebase" ||
		command.name == "bisect" && len(command.args) > 0 && command.args[0] == "run" ||
		command.name == "submodule" && len(command.args) > 0 && command.args[0] == "foreach"
	if !executes {
		return false
	}
	for _, word := range command.args {
		if strings.Contains(word, opaqueArgument) || strings.Contains(word, opaqueExpansion) {
			return true
		}
	}
	return containsGatedProgram(command.args)
}

func unknownGitCommand(command gitCommand) bool {
	if !command.globalsSafe {
		return true
	}
	if command.name == "" || command.name == "help" {
		return false
	}
	return !map[string]bool{
		"add": true, "blame": true, "bisect": true, "branch": true, "cat-file": true,
		"checkout": true, "cherry-pick": true, "clean": true, "clone": true, "commit": true,
		"config": true, "count-objects": true, "describe": true, "diff": true, "fetch": true,
		"for-each-ref": true, "format-patch": true, "fsck": true, "grep": true, "help": true,
		"init": true, "log": true, "ls-files": true, "ls-remote": true, "ls-tree": true,
		"merge": true, "merge-base": true, "mv": true, "pull": true, "push": true,
		"rebase": true, "reflog": true, "remote": true, "reset": true, "restore": true,
		"revert": true, "rev-list": true, "rev-parse": true, "rm": true, "shortlog": true,
		"show": true, "show-branch": true, "show-ref": true, "sparse-checkout": true,
		"stash": true, "status": true, "submodule": true, "switch": true,
		"symbolic-ref": true, "tag": true, "whatchanged": true, "worktree": true,
	}[command.name]
}

func gitRoutingChanges(command gitCommand) []match {
	if !command.globalsSafe {
		return nil
	}
	name, args := command.name, command.args
	switch name {
	case "remote":
		for _, word := range args {
			if word == "get-url" || word == "show" {
				return nil
			}
			switch word {
			case "add", "set-url", "rename":
				return []match{{"repository_routing_change", "git remote"}}
			}
		}
	case "config":
		var operands []string
		write, readOnly := false, false
		for index := 0; index < len(args); index++ {
			word := args[index]
			switch word {
			case "--get", "--get-all", "--get-regexp", "--get-urlmatch", "--list", "-l":
				readOnly = true
			case "--add", "--replace-all", "--unset", "--unset-all", "--rename-section", "--remove-section", "--edit", "-e":
				write = true
			case "--file", "-f", "--blob", "--type", "--default", "--value":
				index++
			default:
				if strings.HasPrefix(word, "-") {
					continue
				}
				operands = append(operands, word)
			}
		}
		if readOnly && !write {
			return nil
		}
		if len(operands) == 0 {
			if write {
				return []match{{"repository_routing_change", "git config"}}
			}
			return nil
		}
		if !write && len(operands) == 1 {
			return nil
		}
		for _, word := range operands {
			if pushRoutingKey(word) {
				return []match{{"repository_routing_change", "git config"}}
			}
		}
	}
	return nil
}

func pushRoutingKey(word string) bool {
	word = strings.ToLower(word)
	return strings.HasPrefix(word, "remote.") || strings.HasPrefix(word, "url.") ||
		strings.HasPrefix(word, "push.") || strings.HasPrefix(word, "branch.") && strings.Contains(strings.TrimPrefix(word, "branch."), ".push")
}

func gitPush(command gitCommand, policy Policy, facts Facts) (string, string) {
	if !command.globalsSafe || command.name != "push" {
		return "", ""
	}
	var actions, refs []string
	remote := "origin"
	repositorySet := false
	for _, word := range command.args {
		switch {
		case word == "-f" || word == "--force" || word == "--force-with-lease" || word == "--force-if-includes" || strings.HasPrefix(word, "+") || strings.HasPrefix(word, "--force-with-lease="):
			actions = appendUnique(actions, "force_push")
		case word == "--tags" || word == "--follow-tags" || strings.HasPrefix(word, "refs/tags/"):
			actions = appendUnique(actions, "tag_or_release_push")
		case word == "--all" || word == "--mirror" || word == "--delete":
			actions = appendUnique(actions, "destructive_or_unverified_push")
		case strings.HasPrefix(word, "--repo="):
			if len(refs) > 0 {
				return "destructive_or_unverified_push", "git push"
			}
			remote = strings.TrimPrefix(word, "--repo=")
			repositorySet = true
		case word == "--repo":
			return "destructive_or_unverified_push", "git push"
		case word == "-u" || word == "--set-upstream":
			// This flag needs no operand with a refspec.
		case strings.HasPrefix(word, "-"):
			return "destructive_or_unverified_push", "git push"
		default:
			refs = append(refs, word)
		}
	}
	if len(refs) > 0 && !repositorySet {
		remote, refs = refs[0], refs[1:]
		repositorySet = true
	}
	noRefs := len(refs) == 0
	current := facts.Repository.CurrentBranch
	if noRefs {
		if repositorySet {
			// The implicit branch/ref selection belongs to the explicitly named
			// destination, not to the tracked push destination discovered by Git.
			actions = appendUnique(actions, "push_unverified_branch")
		} else {
			target := facts.Repository.PushTarget
			if target.Remote == "" || target.Branch == "" {
				actions = appendUnique(actions, "push_unverified_branch")
			} else {
				remote = target.Remote
				refs = []string{"refs/heads/" + target.Branch}
			}
		}
	}
	if facts.Repository.RemotePushRefs[remote] {
		actions = appendUnique(actions, "destructive_or_unverified_push")
	}
	pushURLs, known := facts.Repository.PushRemotes[remote]
	owned := policy.OwnedPushURLs
	if len(owned) == 0 && remote == "origin" && facts.Repository.Remotes[remote] != "" {
		owned = []string{facts.Repository.Remotes[remote]}
	}
	if !known || len(pushURLs) == 0 || len(owned) == 0 {
		actions = appendUnique(actions, "push_non_owned_remote")
	} else {
		for _, url := range pushURLs {
			if !containsCanonicalURL(owned, url) {
				actions = appendUnique(actions, "push_non_owned_remote")
				break
			}
		}
	}
	for _, ref := range refs {
		if !facts.Repository.TagsComplete && !strings.HasPrefix(ref, "refs/") && ref != "HEAD" {
			actions = appendUnique(actions, "push_unverified_ref")
			continue
		}
		if facts.Repository.Tags[ref] || strings.HasPrefix(ref, "refs/tags/") {
			actions = appendUnique(actions, "tag_or_release_push")
			continue
		}
		destination := ref
		if before, after, found := strings.Cut(ref, ":"); found {
			if before == "" || after == "" {
				actions = appendUnique(actions, "branch_delete_outside_worktree")
				continue
			}
			destination = after
		}
		if destination == "HEAD" || destination == "" {
			actions = appendUnique(actions, "push_unverified_branch")
			continue
		}
		if strings.HasPrefix(destination, "refs/tags/") {
			actions = appendUnique(actions, "tag_or_release_push")
			continue
		}
		branch := strings.TrimPrefix(destination, "refs/heads/")
		before := len(actions)
		actions = branchPushAction(actions, policy, remote, branch, facts.Repository)
		if len(actions) > before {
			continue
		}
		if branch != current && !strings.HasPrefix(destination, "refs/heads/") {
			actions = appendUnique(actions, "push_unverified_ref")
		}
	}
	if len(actions) == 0 {
		return "", ""
	}
	return strings.Join(actions, ","), "git push " + remote
}

func branchPushAction(actions []string, policy Policy, remote, branch string, repository Repository) []string {
	protected := false
	for _, name := range policy.ProtectedBranches {
		protected = protected || strings.TrimPrefix(name, "refs/heads/") == branch
	}
	if !protected {
		name, known := repository.DefaultBranches[remote]
		protected = known && name == branch
		if !known {
			return appendUnique(actions, "push_unverified_branch")
		}
	}
	if protected {
		return appendUnique(actions, "protected_branch_push")
	}
	return actions
}

func branchDelete(words []string, facts Facts) bool {
	deleting := false
	for _, word := range words {
		switch {
		case word == "-d" || word == "-D" || word == "--delete":
			deleting = true
		case strings.HasPrefix(word, "-D") || strings.HasPrefix(word, "--delete="):
			// Inline options can carry a branch. Unclassified attached
			// arguments do not inherit the checked-out-branch exception.
			return true
		}
	}
	if !deleting {
		return false
	}
	for _, word := range words {
		if strings.HasPrefix(word, "-") {
			continue
		}
		branch := strings.TrimPrefix(word, "refs/heads/")
		if facts.Repository.CurrentBranch == "" || branch != facts.Repository.CurrentBranch {
			return true
		}
	}
	// Git refuses deletion of the branch that is checked out here.
	return false
}

func canonicalURL(value string) string {
	value = strings.TrimSuffix(strings.TrimSpace(value), "/")
	value = strings.TrimSuffix(value, ".git")
	return value
}

func containsCanonicalURL(values []string, target string) bool {
	for _, value := range values {
		if canonicalURL(value) == canonicalURL(target) {
			return true
		}
	}
	return false
}

func gitConfigWrite(facts Facts) (bool, error) {
	switch strings.ToLower(facts.ToolName) {
	case "edit", "write":
	default:
		return false, nil
	}
	var input struct {
		FilePath string `json:"file_path"`
		Path     string `json:"path"`
	}
	if err := json.Unmarshal(facts.ToolInput, &input); err != nil {
		return false, errors.New("Edit/Write tool_input must be a JSON object")
	}
	if input.FilePath != "" && input.Path != "" && input.FilePath != input.Path {
		return false, errors.New("Edit/Write tool_input has conflicting file paths")
	}
	path := input.FilePath
	if path == "" {
		path = input.Path
	}
	if path == "" || strings.TrimSpace(path) != path || strings.ContainsRune(path, '\x00') {
		return false, errors.New("Edit/Write tool_input requires one valid file path")
	}
	path = strings.ToLower(filepath.ToSlash(filepath.Clean(path)))
	gitMetadata := strings.HasPrefix(path, ".git/") || strings.Contains(path, "/.git/")
	if path == ".git/config" || strings.HasSuffix(path, "/.git/config") ||
		path == ".git/config.worktree" || strings.HasSuffix(path, "/.git/config.worktree") ||
		(path == "config.worktree" || strings.HasSuffix(path, "/config.worktree")) && gitMetadata {
		return true, nil
	}
	linked := strings.HasPrefix(path, ".git/worktrees/") || strings.Contains(path, "/.git/worktrees/")
	if linked && (path == "config" || strings.HasSuffix(path, "/config")) {
		return true, nil
	}
	return path == ".gitconfig" || strings.HasSuffix(path, "/.gitconfig") ||
		path == ".config/git/config" || strings.HasSuffix(path, "/.config/git/config"), nil
}

func deletionCall(facts Facts) bool {
	switch strings.ToLower(facts.ToolName) {
	case "delete", "delete_file", "remove_file", "remove-item", "unlink":
		return true
	}
	return false
}

func deletionOutside(facts Facts) (bool, error) {
	var fields map[string]any
	if err := json.Unmarshal(facts.ToolInput, &fields); err != nil {
		return false, errors.New("delete tool_input must be a JSON object")
	}
	for _, key := range []string{"path", "file_path", "target"} {
		if value, ok := fields[key].(string); ok && value != "" {
			return outsidePath(value, facts), nil
		}
	}
	return false, errors.New("delete tool_input requires path or file_path")
}

func relativeDeletionAfterDirectoryChange(paths []string, directoryChanges int) bool {
	if directoryChanges == 0 {
		return false
	}
	for _, value := range deletionOperands(paths) {
		if !filepath.IsAbs(value) {
			return true
		}
	}
	return false
}

func resolvableDeletionOperands(paths []string, directoryChanges int) []string {
	var operands []string
	for _, value := range deletionOperands(paths) {
		if directoryChanges > 0 && !filepath.IsAbs(value) {
			continue
		}
		operands = append(operands, value)
	}
	return operands
}

func deletionPaths(paths []string, facts Facts) (bool, error) {
	for _, value := range deletionOperands(paths) {
		if outsidePath(value, facts) {
			return true, nil
		}
	}
	return false, nil
}

func parameterExpansion(words []string) bool {
	for _, word := range words {
		if strings.Contains(word, opaqueExpansion) {
			return true
		}
	}
	return false
}

func programOperand(word string) bool {
	word = strings.ReplaceAll(word, "\\", "/")
	if !strings.Contains(word, "/") {
		return true
	}
	return filepath.IsAbs(word) || strings.HasPrefix(word, "./") || strings.HasPrefix(word, "../") ||
		strings.HasPrefix(word, "~/") || len(word) >= 3 && word[1] == ':' && word[2] == '/'
}

// nonFileCodeInput recognizes streamed code and an interpreter/source call
// without a literal leading script operand. A plain script-file operand
// retains the documented file-code limit.
func nonFileCodeInput(words []string) bool {
	if len(words) < 2 {
		return true
	}
	// Node's test runner discovers ordinary test files instead of reading
	// code from stdin. Stream and descriptor operands still ask below.
	testRunner := words[0] == "node" && words[1] == "--test"
	if !testRunner && (words[1] == "" || strings.HasPrefix(words[1], "-")) {
		return true
	}
	for _, operand := range words[1:] {
		if strings.Contains(operand, opaqueArgument) {
			return true
		}
		switch filepath.Clean(operand) {
		case "/dev/stdin", "/dev/fd/0", "/proc/self/fd/0":
			return true
		}
	}
	return false
}

func streamedMakefile(words []string) bool {
	for index := 1; index < len(words); index++ {
		if !strings.HasPrefix(words[index], "-f") {
			continue
		}
		operand := strings.TrimPrefix(words[index], "-f")
		if operand == "" {
			if index+1 >= len(words) {
				return true
			}
			operand = words[index+1]
		}
		if nonFileCodeInput([]string{words[0], strings.TrimPrefix(operand, "=")}) {
			return true
		}
	}
	return false
}

func containsGatedProgram(words []string) bool {
	for _, word := range words {
		for _, token := range strings.FieldsFunc(word, func(char rune) bool {
			return unicode.IsSpace(char) || unicode.IsControl(char) || strings.ContainsRune(";|&(){}<>=\"'`!+,[]", char)
		}) {
			if !programOperand(token) {
				continue
			}
			switch program(token) {
			case "gh", "glab", "git", "rm", "unlink", "curl", "wget", "eval",
				"sh", "bash", "dash", "zsh", "fish", "ksh", "python", "python2", "python3", "pypy", "ruby", "perl", "node", "deno", "bun":
				return true
			}
		}
	}
	return false
}

// PathOperands returns directory-change and deletion operands using the same
// shell parsing and interpreter unwrapping as classification. The facts layer
// resolves them before Decide; this function performs no filesystem I/O.
func PathOperands(facts Facts) (directories, deletions []string) {
	if deletionCall(facts) {
		var fields map[string]any
		if json.Unmarshal(facts.ToolInput, &fields) == nil {
			for _, key := range []string{"path", "file_path", "target"} {
				if value, ok := fields[key].(string); ok && value != "" {
					return nil, []string{value}
				}
			}
		}
		return nil, nil
	}
	command, ok, err := bashCommand(facts)
	if err != nil || !ok {
		return nil, nil
	}
	directoryChanges := 0
	return pathOperands(command, 0, &directoryChanges)
}

func pathOperands(command string, depth int, directoryChanges *int) (directories, deletions []string) {
	if depth >= maxInlineNesting {
		return nil, nil
	}
	for _, words := range splitCommands(command) {
		part, known := commandArgs(words)
		if !known || len(part) == 0 {
			continue
		}
		part = append([]string{program(part[0])}, part[1:]...)
		switch part[0] {
		case "cd", "pushd":
			operand, hasOperand := directoryOperand(part)
			*directoryChanges++
			// A later relative cd depends on the earlier directory change.
			// Leave it unresolved so classification fails closed.
			if hasOperand && (*directoryChanges == 1 || filepath.IsAbs(operand)) {
				directories = append(directories, operand)
			}
		case "rm", "unlink":
			deletions = append(deletions, resolvableDeletionOperands(part[1:], *directoryChanges)...)
		case "git":
			if command := parseGit(part); command.name == "rm" {
				deletions = append(deletions, resolvableDeletionOperands(command.args, *directoryChanges)...)
			}
		case "sh", "bash", "dash", "zsh", "fish", "ksh", "python", "python2", "python3", "pypy", "ruby", "perl", "node", "deno", "bun", "source", ".":
			payloads, _ := inlineScripts(part)
			for _, script := range payloads {
				nestedDirectories, nestedDeletions := pathOperands(script, depth+1, directoryChanges)
				directories = append(directories, nestedDirectories...)
				deletions = append(deletions, nestedDeletions...)
			}
		}
	}
	return directories, deletions
}

func directoryOperand(part []string) (string, bool) {
	for index := 1; index < len(part); index++ {
		switch part[index] {
		case "-P", "-L":
			continue
		case "--":
			if index+1 < len(part) {
				return part[index+1], true
			}
			return "", false
		default:
			return part[index], true
		}
	}
	return "", false
}

func deletionOperands(paths []string) []string {
	var operands []string
	for _, value := range paths {
		if strings.HasPrefix(value, "-") || value == "--" {
			continue
		}
		operands = append(operands, value)
	}
	return operands
}

func outsideDirectory(path string, facts Facts) bool {
	root := facts.Repository.ResolvedWorktree
	cwd := facts.Cwd
	if cwd == "" {
		cwd = facts.Repository.Worktree
	}
	if root == "" || cwd == "" || !filepath.IsAbs(root) || !filepath.IsAbs(cwd) || strings.ContainsAny(path, "\x00\x02\x03\x04*?[") || strings.HasPrefix(path, "~") {
		return true
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	resolved, ok := facts.ResolvedDirectories[filepath.Clean(path)]
	if !ok || !filepath.IsAbs(resolved.Logical) || !filepath.IsAbs(resolved.Physical) {
		return true
	}
	return resolvedPathOutside(root, resolved.Logical) || resolvedPathOutside(root, resolved.Physical)
}

func outsidePath(path string, facts Facts) bool {
	root := facts.Repository.ResolvedWorktree
	cwd := facts.Cwd
	if cwd == "" {
		cwd = root
	}
	if root == "" || cwd == "" || !filepath.IsAbs(root) || !filepath.IsAbs(cwd) || strings.ContainsAny(path, "\x00\x02\x03\x04*?[") || strings.HasPrefix(path, "~") {
		return true
	}
	key, _, _ := DeletionResolutionTarget(cwd, path)
	resolved, ok := facts.ResolvedDirectories[key]
	if !ok || !filepath.IsAbs(resolved.Physical) {
		return true
	}
	return resolvedPathOutside(root, resolved.Physical)
}

// DeletionResolutionTarget returns one lookup key and the logical and physical
// paths to resolve. A trailing slash or /. makes the operand itself the target;
// otherwise deletion is controlled by its physical parent.
func DeletionResolutionTarget(cwd, operand string) (key, logicalPath, physicalPath string) {
	path := operand
	if !filepath.IsAbs(path) {
		path = cwd + string(filepath.Separator) + path
	}
	if strings.HasSuffix(path, "/") || strings.HasSuffix(path, string(filepath.Separator)) || strings.HasSuffix(path, "/.") || strings.HasSuffix(path, string(filepath.Separator)+".") {
		key = filepath.Clean(path)
		return key, key, path
	}
	parent := rawParentPath(path)
	key = filepath.Clean(parent)
	return key, key, parent
}

func rawParentPath(path string) string {
	index := strings.LastIndex(path, string(filepath.Separator))
	if index < 0 {
		return "."
	}
	if index == 0 {
		return string(filepath.Separator)
	}
	return path[:index]
}

func resolvedPathOutside(root, path string) bool {
	relative, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return true
	}
	for _, segment := range strings.Split(relative, string(filepath.Separator)) {
		if segment == ".git" {
			return true
		}
	}
	return false
}

func externalCommand(words []string) bool {
	write, destination := false, false
	for index, word := range words[1:] {
		lower := strings.ToLower(word)
		if index+2 < len(words) && (lower == "-x" || lower == "--request" || lower == "--method") {
			switch strings.ToUpper(words[index+2]) {
			case "POST", "PUT", "PATCH", "DELETE":
				write = true
			}
		}
		if strings.HasPrefix(lower, "--request=") {
			switch strings.ToUpper(strings.TrimPrefix(lower, "--request=")) {
			case "POST", "PUT", "PATCH", "DELETE":
				write = true
			}
		}
		if strings.HasPrefix(lower, "http") && (strings.Contains(lower, "slack") || strings.Contains(lower, "discord") || strings.Contains(lower, "webhook")) {
			destination = true
		}
		if lower == "-xpost" || lower == "-xput" || lower == "-xpatch" || lower == "-xdelete" || lower == "--post" || strings.HasPrefix(lower, "--data") || strings.HasPrefix(lower, "--post-data=") || strings.HasPrefix(lower, "--post-file=") || lower == "-d" {
			write = true
		}
	}
	return write && destination
}

func externalWrite(tool string) bool {
	lower := strings.ToLower(tool)
	if strings.HasSuffix(lower, "executewrite") || strings.HasSuffix(lower, "executedestructive") {
		return true
	}
	service := false
	for _, name := range []string{"slack", "discord", "teams", "telegram", "webhook", "email", "jira", "linear", "twitter"} {
		if strings.Contains(lower, name) {
			service = true
			break
		}
	}
	if !service {
		return false
	}
	for _, verb := range []string{"send", "post", "create", "write", "comment", "reply", "message", "update", "execute"} {
		if strings.Contains(lower, verb) {
			return true
		}
	}
	return false
}

func relevantText(command string) bool {
	command = strings.Map(func(char rune) rune {
		if unicode.IsSpace(char) || strings.ContainsRune("\"'`,[]{}()", char) {
			return ' '
		}
		return char
	}, command)
	command = " " + strings.Join(strings.Fields(command), " ") + " "
	for _, value := range []string{"gh pr", "glab mr", "gh api", "glab api", "gh release", "glab release", "git push", "git branch", " rm ", "curl ", "wget ", "slack", "webhook"} {
		if strings.Contains(command, value) {
			return true
		}
	}
	return false
}

// SHORTCUT: inspect at most 64 shell substitutions per simple command; more
// ask. Raise this only with a linear parser and bounded-CPU tests.
const maxOpaqueCommands = 64

// These markers preserve the distinction between literal arguments, shell
// expansions, and redirections. Unknown expansions must never become an
// ordinary command merely by hiding an unsupported intermediate program.
const (
	opaqueArgument  = "\x00"
	opaqueCommand   = "\x00("
	opaqueExpansion = "\x02"
	opaqueBacktick  = "\x03"
)

func splitCommands(input string) [][]string {
	var groups [][]string
	var words []string
	var word strings.Builder
	var quote rune
	escaped := false
	backtick := false
	flushWord := func() {
		if word.Len() > 0 {
			words = append(words, word.String())
			word.Reset()
		}
	}
	flushCommand := func() {
		flushWord()
		if len(words) > 0 {
			groups = append(groups, words)
			words = nil
		}
	}
	inputRunes := []rune(input)
	for index, char := range inputRunes {
		if escaped {
			if char != '\n' {
				word.WriteRune(char)
			}
			escaped = false
			continue
		}
		if char == '\\' && quote != '\'' {
			escaped = true
			continue
		}
		if quote != 0 {
			if char == quote {
				quote = 0
				continue
			}
			if quote != '\'' && char == '$' {
				word.WriteString(expansionMarker(inputRunes, index))
				continue
			}
			if quote != '\'' && char == '`' {
				if backtick {
					backtick = false
					flushWord()
				} else {
					word.WriteString(opaqueBacktick)
					backtick = true
				}
				continue
			}
			word.WriteRune(char)
			continue
		}
		if char == '\'' || char == '"' {
			quote = char
			continue
		}
		if char == '`' {
			if backtick {
				backtick = false
				flushWord()
			} else {
				word.WriteString(opaqueBacktick)
				backtick = true
			}
			continue
		}
		if char == '$' {
			word.WriteString(expansionMarker(inputRunes, index))
			continue
		}
		if char == '<' || char == '>' {
			word.WriteString(opaqueArgument)
			continue
		}
		if char == '\n' {
			flushCommand()
			continue
		}
		if unicode.IsSpace(char) {
			flushWord()
			continue
		}
		if strings.ContainsRune(";|&(){}", char) {
			flushCommand()
			continue
		}
		word.WriteRune(char)
	}
	if quote != 0 || escaped || backtick {
		word.WriteString(opaqueArgument)
	}
	flushCommand()
	return groups
}

func toolMatch(pattern, tool string) bool {
	matched, err := filepath.Match(pattern, tool)
	return err == nil && matched
}
