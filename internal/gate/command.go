package gate

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/cases"
)

func classify(policy Policy, facts Facts) (match, error) {
	if facts.directoryChain == 0 {
		if DirectoryChainTrusted(facts) {
			facts.directoryChain = 1
		} else {
			facts.directoryChain = -1
		}
	}
	var matches []match
	if policy.defaultsEnabled() {
		if command, ok, err := bashCommand(facts); err != nil {
			return match{}, err
		} else if ok {
			directoryChanges := 0
			for _, words := range splitCommands(command) {
				matches = append(matches, classifyWords(words, policy, facts, &directoryChanges)...)
			}
			if directoryChanges > 0 && mentionsCDPATH(command) && cdpathSensitiveDirectoryChange(command) {
				matches = append(matches, match{action: "unverified_shell", target: "CDPATH"})
			} else if AmbientCDPATHTargetChangesDecision(facts) {
				matches = append(matches, match{action: "unverified_shell", target: "CDPATH"})
			}
		}
		if externalWrite(facts.ToolName) {
			matches = append(matches, match{action: "external_message", target: facts.ToolName})
		}
		if action, err := protectedConfigWrite(facts); err != nil {
			return match{}, err
		} else if action != "" {
			matches = append(matches, match{action: action, target: facts.ToolName})
		}
		if deletionCall(facts) {
			outside, err := deletionOutside(facts)
			if err != nil {
				return match{}, err
			}
			if outside {
				matches = append(matches, match{action: "file_delete_outside_worktree", target: facts.ToolName})
			}
		}
	}
	for _, rule := range policy.Rules {
		matched := toolMatch(rule.Tool, facts.ToolName) || strings.EqualFold(rule.Tool, facts.ToolName)
		if command, ok, _ := bashCommand(facts); ok && rule.CommandPrefix != "" {
			matched = command == rule.CommandPrefix || strings.HasPrefix(command, rule.CommandPrefix+" ")
		}
		if matched {
			matches = append(matches, match{action: "custom_rule", target: facts.ToolName})
		}
	}
	if len(matches) == 0 {
		return match{}, nil
	}
	var actions, targets, details []string
	var pullRequest *PullRequestMerge
	pullRequestMerges := 0
	for _, item := range matches {
		actions = appendUnique(actions, item.action)
		targets = appendUnique(targets, item.target)
		if item.detail != "" {
			details = appendUnique(details, item.detail)
		}
		if item.pullRequest != nil {
			pullRequest = item.pullRequest
			pullRequestMerges++
		}
	}
	return match{action: strings.Join(actions, ","), target: strings.Join(targets, ","), detail: strings.Join(details, "; "),
		pullRequest: pullRequest, pullRequestMerges: pullRequestMerges}, nil
}

var recursiveDeleteScriptPattern = regexp.MustCompile(`(?i)rmtree|rm_rf|rm_r\b|rimraf|rmSync|remove_entry|remove_tree|remove_dir|\brm\s*\(|deno\.remove`)

func recursiveDeleteCommand(words []string) bool {
	if len(words) == 0 {
		return false
	}
	switch program(words[0]) {
	case "rm":
		return recursiveDeleteOptions(words[1:])
	case "git":
		command := parseGit(words)
		return command.name == "rm" && recursiveDeleteOptions(command.args)
	case "find":
		for index, word := range words[1:] {
			if word == "-delete" {
				return true
			}
			if word == "-exec" || word == "-execdir" || word == "-ok" || word == "-okdir" {
				if index+2 < len(words) {
					switch program(words[index+2]) {
					case "rm", "rmdir", "unlink", "shred":
						return true
					}
				}
			}
		}
	case "rimraf":
		return true
	case "npx", "bunx":
		return slices.ContainsFunc(words[1:], func(word string) bool { return word == "rimraf" || strings.HasPrefix(word, "rimraf@") })
	case "python", "python2", "python3", "pypy", "ruby", "perl", "node", "deno", "bun":
		return recursiveDeleteScriptPattern.MatchString(strings.Join(words[1:], " "))
	}
	return false
}

func recursiveDeleteOptions(words []string) bool {
	for _, word := range words {
		if word == "--" {
			break
		}
		if longOption(word, "--recursive") {
			return true
		}
		if strings.HasPrefix(word, "-") && !strings.HasPrefix(word, "--") && strings.ContainsAny(word[1:], "rR") {
			return true
		}
	}
	return false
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
			out = append(out, match{action: "unverified_shell", target: words[0]})
			break
		}
	}
	direct := func(words []string) {
		part, known := commandArgs(words)
		if !known {
			out = append(out, match{action: "unverified_shell", target: words[0]})
			return
		}
		if len(part) == 0 {
			return
		}
		if parameterExpansion(part[:1]) || strings.Contains(part[0], opaqueArgument) {
			out = append(out, match{action: "unverified_shell", target: part[0]})
		}
		part = append([]string{program(part[0])}, part[1:]...)
		if policy.RequireRecursiveDeleteApproval && recursiveDeleteCommand(part) {
			out = append(out, match{action: "recursive_delete", target: part[0]})
		}
		switch part[0] {
		case "amq-board":
			if len(part) >= 3 && part[1] == "passkey" && (part[2] == "register" || part[2] == "remove") {
				out = append(out, match{action: "agent_config_change", target: strings.Join(part[:3], " ")})
			}
		case "gh", "glab":
			out = append(out, forge(part)...)
		case "git":
			command := parseGit(part)
			if shared, ok := sharedCheckoutMatch(command, facts); ok {
				out = append(out, shared)
			}
			if unverifiedGitContext(command) || unknownGitCommand(command) || unverifiedGitExecution(command) {
				out = append(out, match{action: "unverified_git_context", target: "git"})
			}
			out = append(out, gitRoutingChanges(command)...)
			out = append(out, gitLocalDeletes(command)...)
			if push, target, detail := gitPush(command, policy, facts); target != "" {
				out = append(out, match{action: push, target: target, detail: detail})
			}
			if command.name == "branch" && branchDelete(command.args, facts) {
				out = append(out, match{action: "branch_delete_outside_worktree", target: "git branch"})
			}
			if command.name == "rm" {
				if outside, err := deletionPaths(command.args, facts, *directoryChanges > 0); err != nil || outside {
					out = append(out, match{action: "file_delete_outside_worktree", target: "git rm"})
				}
			}
		case "rm", "unlink":
			if parameterExpansion(part[1:]) {
				out = append(out, match{action: "unverified_shell", target: part[0]})
			}
			if outside, err := deletionPaths(part[1:], facts, *directoryChanges > 0); err != nil || outside {
				out = append(out, match{action: "file_delete_outside_worktree", target: part[0]})
			}
		case "curl", "wget":
			if parameterExpansion(part[1:]) {
				out = append(out, match{action: "unverified_shell", target: part[0]})
			}
			if externalCommand(part) {
				out = append(out, match{action: "external_message", target: part[0]})
			}
		case "make":
			if streamedMakefile(part) || containsGatedProgram(part[1:]) {
				out = append(out, match{action: "unverified_shell", target: part[0]})
			}
		case "echo", "printf", "grep":
			// These forms consume their arguments as data. Command
			// substitutions are still classified separately as commands.
		case "rg":
			for _, arg := range part[1:] {
				if arg == "--pre" || strings.HasPrefix(arg, "--pre=") || arg == "--hostname-bin" || strings.HasPrefix(arg, "--hostname-bin=") {
					if containsGatedProgram(part[1:]) {
						out = append(out, match{action: "unverified_shell", target: part[0]})
					}
					break
				}
			}
		case "cd", "pushd":
			operand, hasOperand, validOperand := directoryOperand(part)
			*directoryChanges++
			if !validOperand || !hasOperand || operand == "-" || strings.HasPrefix(operand, "+") || outsideDirectory(operand, facts) {
				out = append(out, match{action: "unverified_shell", target: part[0]})
			}
		case "eval":
			for _, arg := range part[1:] {
				if strings.Contains(arg, "$") || parameterExpansion([]string{arg}) {
					out = append(out, match{action: "unverified_shell", target: part[0]})
					break
				}
			}
			out = append(out, classifyInline(strings.Join(part[1:], " "), part[0], depth, policy, facts, directoryChanges)...)
		case "sh", "bash", "dash", "zsh", "fish", "ksh", "python", "python2", "python3", "pypy", "ruby", "perl", "node", "deno", "bun", "source", ".":
			if parameterExpansion(part[1:]) {
				out = append(out, match{action: "unverified_shell", target: part[0]})
			}
			payloads, hasCode := inlineScripts(part)
			if !hasCode && nonFileCodeInput(part) {
				out = append(out, match{action: "unverified_shell", target: part[0]})
			}
			interpreterFacts := facts
			interpreterFacts.Checkout = CheckoutUnknown
			var nested []match
			for _, script := range payloads {
				nested = append(nested, classifyInline(script, part[0], depth, policy, interpreterFacts, directoryChanges)...)
			}
			out = append(out, nested...)
			if hasCode && len(nested) == 0 {
				for _, script := range payloads {
					if command, ok := sharedCheckoutText(script); ok && facts.Seats != SeatsAbsent {
						if !command.globalsSafe {
							out = append(out, match{action: "unverified_git_context", target: "git"})
							continue
						}
						if result, matched := sharedCheckoutMatch(command, interpreterFacts); matched {
							out = append(out, result)
						}
					}
				}
				if relevantText(strings.Join(payloads, "\n")) {
					out = append(out, match{action: "unverified_shell", target: part[0]})
				}
			}
		default:
			if containsGatedProgram(part[1:]) {
				out = append(out, match{action: "unverified_shell", target: part[0]})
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
				return append(out, match{action: "unverified_shell", target: words[0]})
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
		return []match{{action: "unverified_shell", target: tool}}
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

// parseGitText recovers a covered verb after Git global options for opaque
// interpreter payloads. It never marks those globals safe.
func parseGitText(words []string) gitCommand {
	command := parseGit(words)
	if command.name != "" || command.globalsSafe {
		return command
	}
	for index := 1; index < len(words); index++ {
		word := words[index]
		if !strings.HasPrefix(word, "-") {
			command.name, command.args = word, words[index+1:]
			return command
		}
		switch {
		case word == "-P" || word == "--no-pager" || word == "--":
			continue
		case word == "-C" || word == "-c" || word == "--git-dir" || word == "--work-tree" || word == "--namespace" || word == "--exec-path":
			index++
		case strings.HasPrefix(word, "--git-dir=") || strings.HasPrefix(word, "--work-tree=") || strings.HasPrefix(word, "--namespace=") || strings.HasPrefix(word, "--exec-path="):
			continue
		default:
			for next := index + 1; next < len(words); next++ {
				if sharedCheckoutVerbName(words[next]) {
					command.name, command.args = words[next], words[next+1:]
					return command
				}
			}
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
	if parameterExpansion([]string{value}) {
		return nil, true, false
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

func expansionMarker(input []rune, index int, quoted bool) string {
	if index+1 < len(input) && input[index+1] == '(' {
		return opaqueCommand
	}
	if !quoted {
		return opaqueUnquotedExpansion
	}
	if index+1 >= len(input) {
		return opaqueUnquotedExpansion
	}
	if input[index+1] == '{' {
		for offset := index + 2; offset < len(input); offset++ {
			if input[offset] == '}' {
				if offset == index+2 || !shellNameStart(input[index+2]) {
					return opaqueUnquotedExpansion
				}
				return opaqueExpansion
			}
			if !shellNameChar(input[offset]) {
				return opaqueUnquotedExpansion
			}
		}
		return opaqueUnquotedExpansion
	}
	if !shellNameStart(input[index+1]) {
		return opaqueUnquotedExpansion
	}
	offset := index + 2
	for offset < len(input) && shellNameChar(input[offset]) {
		offset++
	}
	if offset < len(input) && input[offset] == '[' {
		return opaqueUnquotedExpansion
	}
	return opaqueExpansion
}

func shellNameStart(char rune) bool {
	return char == '_' || char >= 'A' && char <= 'Z' || char >= 'a' && char <= 'z'
}

func shellNameChar(char rune) bool {
	return shellNameStart(char) || char >= '0' && char <= '9'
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
		return []match{{action: "forge_write_api", target: words[0] + " api"}}
	}
	return nil
}

// ValidPullRequestHead reports whether head is one lowercase Git commit SHA.
func ValidPullRequestHead(head string) bool {
	if len(head) != 40 {
		return false
	}
	for _, char := range head {
		if char < '0' || char > '9' && char < 'a' || char > 'f' {
			return false
		}
	}
	return true
}

func validPullRequestNumber(value string) bool {
	number, err := strconv.ParseInt(value, 10, 32)
	return err == nil && number > 0 && strconv.FormatInt(number, 10) == value
}

func validPullRequestHost(host string) bool {
	if len(host) > 253 {
		return false
	}
	// gh rewrites upper case, www., github.com and github.localhost
	// subdomains, and extra labels before a ghe.com tenant to another host.
	tenant, ghe := strings.CutSuffix(host, ".ghe.com")
	if host != strings.ToLower(host) || strings.HasPrefix(host, "www.") ||
		host != "github.com" && strings.HasSuffix(host, ".github.com") ||
		host != "github.localhost" && strings.HasSuffix(host, ".github.localhost") ||
		ghe && strings.Contains(tenant, ".") {
		return false
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, char := range label {
			if char != '-' && (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') && (char < '0' || char > '9') {
				return false
			}
		}
	}
	return true
}

func validPullRequestRepo(value string) bool {
	if parameterExpansion([]string{value}) || strings.ContainsAny(value, "\\:#{}*?[()^~@") {
		return false
	}
	parts := strings.Split(value, "/")
	if len(parts) != 3 || !validPullRequestHost(parts[0]) {
		return false
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.ContainsFunc(part, unicode.IsSpace) {
			return false
		}
	}
	return true
}

// bindPullRequestIdentity makes the PR number and repository explicit typed
// facts. A number needs --repo; a URL carries its own repository evidence.
func bindPullRequestIdentity(merge *PullRequestMerge) bool {
	if validPullRequestNumber(merge.Target) {
		return validPullRequestRepo(merge.Repo)
	}
	if !strings.HasPrefix(merge.Target, "https://") {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(merge.Target, "https://"), "/")
	if len(parts) != 5 || parts[3] != "pull" || !validPullRequestNumber(parts[4]) {
		return false
	}
	repo := parts[0] + "/" + parts[1] + "/" + parts[2]
	if !validPullRequestRepo(repo) || merge.Repo != "" && merge.Repo != repo {
		return false
	}
	merge.Target = parts[4]
	merge.Repo = repo
	return true
}

// parsePullRequestMerge reads only typed merge facts. Every flag must be
// known: skipping an unknown flag could hide the head flag in its value.
func parsePullRequestMerge(words []string, verbIndex int) *PullRequestMerge {
	merge := &PullRequestMerge{}
	for index := 2; index < verbIndex; index++ {
		word := words[index]
		switch {
		case word == "-R" || word == "--repo":
			index++
			merge.Repo = words[index]
		case strings.HasPrefix(word, "-R"):
			merge.Repo = strings.TrimPrefix(strings.TrimPrefix(word, "-R"), "=")
		case strings.HasPrefix(word, "--repo="):
			merge.Repo = strings.TrimPrefix(word, "--repo=")
		}
	}
	for _, word := range words[verbIndex+1:] {
		if strings.HasPrefix(word, "#") || strings.Contains(word, opaqueArgument) || splittingExpansion(word) ||
			strings.Contains(word, opaqueBacktick) || strings.ContainsAny(word, "{}*?[()^") {
			return &PullRequestMerge{}
		}
	}
	seenHead := false
	disableAuto := false
	operands := false
	for index := verbIndex + 1; index < len(words); index++ {
		word := words[index]
		if operands {
			if merge.Target == "" {
				merge.Target = word
			}
			continue
		}
		if word == "--" {
			operands = true
			continue
		}
		if strings.HasPrefix(word, "--") {
			name, value, hasValue := strings.Cut(word, "=")
			switch name {
			case "--match-head-commit":
				if seenHead {
					return &PullRequestMerge{}
				}
				seenHead = true
				if !hasValue {
					index++
					if index == len(words) {
						return &PullRequestMerge{}
					}
					value = words[index]
				}
				merge.Head = value
			case "--repo":
				if !hasValue {
					index++
					if index == len(words) {
						return &PullRequestMerge{}
					}
					value = words[index]
				}
				merge.Repo = value
			case "--author-email", "--body", "--body-file", "--subject":
				if !hasValue {
					index++
					if index == len(words) {
						return &PullRequestMerge{}
					}
				}
			case "--admin", "--auto", "--delete-branch", "--merge", "--rebase", "--squash":
				if hasValue && value != "true" && value != "false" {
					return &PullRequestMerge{}
				}
			case "--disable-auto":
				disableAuto = true
				if hasValue {
					switch value {
					case "true":
					case "false":
						disableAuto = false
					default:
						return &PullRequestMerge{}
					}
				}
			default:
				return &PullRequestMerge{}
			}
			continue
		}
		if strings.HasPrefix(word, "-") && word != "-" {
			group := word[1:]
			for len(group) > 0 {
				flag := group[0]
				group = group[1:]
				switch flag {
				case 'd', 'm', 'r', 's':
				case 'A', 'b', 'F', 'R', 't':
					value := group
					if value == "" {
						index++
						if index == len(words) {
							return &PullRequestMerge{}
						}
						value = words[index]
					}
					if flag == 'R' {
						merge.Repo = strings.TrimPrefix(value, "=")
					}
					group = ""
				default:
					return &PullRequestMerge{}
				}
			}
			continue
		}
		if merge.Target == "" {
			merge.Target = word
		}
	}
	merge.DisableAuto = disableAuto
	if !disableAuto && !bindPullRequestIdentity(merge) {
		return &PullRequestMerge{}
	}
	return merge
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
	if unit == "gh" || unit == "glab" {
		// Both forge CLIs accept inherited repository flags before the command group.
		lead := 1
		for lead < len(words) && (words[lead] == "-R" || words[lead] == "--repo" ||
			strings.HasPrefix(words[lead], "-R") || strings.HasPrefix(words[lead], "--repo=")) {
			if words[lead] == "-R" || words[lead] == "--repo" {
				lead++
			}
			lead++
		}
		group := "pr"
		if unit == "glab" {
			group = "mr"
		}
		if lead > 1 && lead < len(words) && words[lead] == group {
			out := forge(slices.Concat([]string{unit, group}, words[1:lead], words[lead+1:]))
			if slices.ContainsFunc(out, func(item match) bool { return item.pullRequest != nil || item.action == "mr_merge" }) {
				return out
			}
			return []match{{action: "repository_routing_change", target: target}}
		}
	}
	if unit == "gh" && shellOpaque(noun) {
		return dynamicPullRequestRepo(words[1:], target)
	}
	if unit == "glab" && shellOpaque(noun) {
		return []match{{action: "unverified_shell", target: target}}
	}
	if unit == "gh" {
		if !knownGhCommand(noun) {
			return []match{{action: "repository_routing_change", target: target}}
		}
		if len(words) >= 3 && (noun == "alias" && (words[2] == "set" || words[2] == "import") || noun == "extension" && words[2] == "install") {
			return []match{{action: "repository_routing_change", target: target}}
		}
	}
	if len(words) < 3 {
		return nil
	}
	if words[1] == "api" {
		return forgeAPI(words)
	}
	verbIndex := 2
repoFlags:
	for pullRequestGroup(unit, noun) && verbIndex < len(words) {
		word := words[verbIndex]
		switch {
		case word == "-R" || word == "--repo":
			if verbIndex+1 < len(words) && splittingExpansion(words[verbIndex+1]) {
				return dynamicPullRequestRepo(words[verbIndex:], target)
			}
			verbIndex += 2
		case strings.HasPrefix(word, "-R") && !strings.HasPrefix(word, "--") || strings.HasPrefix(word, "--repo="):
			if splittingExpansion(word) {
				return dynamicPullRequestRepo(words[verbIndex:], target)
			}
			verbIndex++
		default:
			break repoFlags
		}
	}
	if verbIndex >= len(words) {
		if pullRequestGroup(unit, noun) {
			return []match{{action: "unverified_shell", target: target}}
		}
		return nil
	}
	verb := words[verbIndex]
	target = unit + " " + noun + " " + verb
	if (noun == "pr" || noun == "mr" || noun == "release" || noun == "issue") && shellOpaque(verb) {
		if unit == "gh" && noun == "pr" {
			return dynamicPullRequestRepo(words[verbIndex:], target)
		}
		return []match{{action: "unverified_shell", target: target}}
	}
	if unit == "gh" && noun == "pr" && (verb == "merge" || verb == "close" || verb == "reopen" || verb == "ready" || verb == "edit") {
		if verb == "merge" {
			return []match{{action: "pr_merge", target: target, pullRequest: parsePullRequestMerge(words, verbIndex)}}
		}
		return []match{{action: "pr_" + verb, target: target}}
	}
	if unit == "glab" && noun == "mr" && verb == "update" {
		if forgeHelp(words[verbIndex+1:]) {
			return nil
		}
		return []match{{action: "mr_edit", target: target}}
	}
	if unit == "glab" && noun == "mr" && (verb == "merge" || verb == "approve" || verb == "close" || verb == "reopen" || verb == "delete" || verb == "revoke" || verb == "unapprove") {
		return []match{{action: "mr_" + verb, target: target}}
	}
	if noun == "pr" && verb == "review" {
		return forgeReview(words[verbIndex+1:], target)
	}
	if unit == "glab" && noun == "mr" && (verb == "note" || verb == "comment") {
		if forgeHelp(words[verbIndex+1:]) {
			return nil
		}
		return []match{{action: "external_message", target: target}}
	}
	if noun == "pr" && verb == "comment" || noun == "issue" && verb == "comment" {
		return []match{{action: "external_message", target: target}}
	}
	if noun == "release" {
		switch verb {
		case "create", "delete", "edit", "upload", "delete-asset":
			return []match{{action: "release_" + verb, target: target}}
		}
	}
	if pullRequestGroup(unit, noun) && !knownForgeVerb(unit, noun, verb) {
		return []match{{action: "unverified_shell", target: target}}
	}
	return nil
}

func pullRequestGroup(unit, noun string) bool {
	return unit == "gh" && noun == "pr" || unit == "glab" && noun == "mr"
}

func knownForgeVerb(unit, noun, verb string) bool {
	if verb == "-h" || verb == "--help" {
		return true
	}
	if unit == "gh" && noun == "pr" {
		switch verb {
		case "checks", "checkout", "close", "comment", "create", "diff", "edit", "list", "lock",
			"merge", "ready", "reopen", "revert", "review", "status", "unlock", "update-branch", "view":
			return true
		}
	}
	if unit == "glab" && noun == "mr" {
		switch verb {
		case "approve", "checkout", "close", "comment", "create", "delete", "diff", "edit", "list", "lock",
			"merge", "rebase", "reopen", "review", "revoke", "show", "status", "todo", "unapprove", "unlock", "update", "view":
			return true
		}
	}
	return false
}

func forgeHelp(args []string) bool {
	return len(args) == 1 && (args[0] == "-h" || args[0] == "--help")
}

func forgeReview(args []string, target string) []match {
	approve, body := false, false
	for index := 0; index < len(args); index++ {
		word := args[index]
		if word == "--" {
			break
		}
		switch {
		case word == "--approve":
			approve = true
			continue
		case strings.HasPrefix(word, "--approve="):
			if splittingExpansion(word) {
				return []match{{action: "unverified_shell", target: target}}
			}
			approve = optionalBool(strings.TrimPrefix(word, "--approve="))
			continue
		case word == "--body" || word == "--body-file":
			body = true
			if index+1 < len(args) {
				index++
				if splittingExpansion(args[index]) {
					return []match{{action: "unverified_shell", target: target}}
				}
			}
			continue
		case strings.HasPrefix(word, "--body=") || strings.HasPrefix(word, "--body-file="):
			if splittingExpansion(word) {
				return []match{{action: "unverified_shell", target: target}}
			}
			body = true
			continue
		case word == "--repo":
			if index+1 < len(args) {
				index++
				if splittingExpansion(args[index]) {
					return []match{{action: "unverified_shell", target: target}}
				}
			}
			continue
		case strings.HasPrefix(word, "--repo="):
			if splittingExpansion(word) {
				return []match{{action: "unverified_shell", target: target}}
			}
			continue
		}
		if shellOpaque(word) && (len(word) < 2 || word[0] != '-' || word[1] == '-') {
			return []match{{action: "unverified_shell", target: target}}
		}
		if len(word) < 2 || word[0] != '-' || word[1] == '-' {
			continue
		}
	short:
		for offset := 1; offset < len(word); offset++ {
			if shellMarker(word[offset]) {
				return []match{{action: "unverified_shell", target: target}}
			}
			switch word[offset] {
			case 'a':
				approve = true
				if offset+1 < len(word) && word[offset+1] == '=' {
					approve = optionalBool(word[offset+2:])
					break short
				}
			case 'b', 'F':
				body = true
				if splittingExpansion(word[offset+1:]) {
					return []match{{action: "unverified_shell", target: target}}
				}
				if offset+1 == len(word) && index+1 < len(args) {
					index++
					if splittingExpansion(args[index]) {
						return []match{{action: "unverified_shell", target: target}}
					}
				}
				break short
			case 'R':
				if splittingExpansion(word[offset+1:]) {
					return []match{{action: "unverified_shell", target: target}}
				}
				if offset+1 == len(word) && index+1 < len(args) {
					index++
					if splittingExpansion(args[index]) {
						return []match{{action: "unverified_shell", target: target}}
					}
				}
				break short
			}
		}
	}
	if approve {
		return []match{{action: "pr_approve", target: target}}
	}
	if body {
		return []match{{action: "pr_review", target: target}}
	}
	return nil
}

func optionalBool(value string) bool {
	enabled, err := strconv.ParseBool(value)
	return err != nil || enabled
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
		if shellOpaque(word) {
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

func gitLocalDeletes(command gitCommand) []match {
	if !command.globalsSafe {
		return nil
	}
	switch command.name {
	case "worktree":
		if len(command.args) == 0 {
			return nil
		}
		verb := command.args[0]
		if !knownWorktreeVerb(verb) {
			return []match{{action: "unverified_shell", target: "git worktree"}}
		}
		if verb != "remove" {
			return nil
		}
		for _, word := range command.args[1:] {
			if word == "--" {
				break
			}
			if shellOpaque(word) {
				return []match{{action: "unverified_shell", target: "git worktree remove"}}
			}
			if longOption(word, "--force") || strings.HasPrefix(word, "-f") && !strings.HasPrefix(word, "--") {
				return []match{{action: "worktree_remove_force", target: "git worktree remove"}}
			}
		}
	case "clean":
		if action := destructiveClean(command.args); action != "" {
			return []match{{action: action, target: "git clean"}}
		}
	}
	return nil
}

func longOption(word, option string) bool {
	return len(word) >= 3 && strings.HasPrefix(option, word)
}

func knownWorktreeVerb(verb string) bool {
	switch verb {
	case "add", "list", "lock", "move", "prune", "remove", "repair", "unlock", "-h", "--help":
		return true
	}
	return false
}

type cleanOptions struct {
	destructive, dryRun, force, interactive, unknown, unverified bool
}

func destructiveClean(args []string) string {
	options := parseCleanOptions(args)
	if options.unverified {
		return "unverified_shell"
	}
	if options.destructive && !options.dryRun {
		return "clean_destructive"
	}
	return ""
}

func parseCleanOptions(args []string) cleanOptions {
	var options cleanOptions
	for index := 0; index < len(args); index++ {
		word := args[index]
		if word == "--" {
			break
		}
		if strings.HasPrefix(word, "--no-") {
			if shellOpaque(word) {
				options.unverified = true
			}
			options.destructive = true
			options.dryRun = false
			continue
		}
		if longOption(word, "--dry-run") {
			options.dryRun = true
			continue
		}
		if longOption(word, "--force") {
			options.force = true
			continue
		}
		if longOption(word, "--interactive") {
			options.interactive = true
			continue
		}
		if longOption(word, "--exclude") {
			if index+1 < len(args) {
				index++
				if splittingExpansion(args[index]) {
					options.unverified = true
				}
			}
			continue
		}
		if strings.HasPrefix(word, "--exclude=") {
			if splittingExpansion(word) {
				options.unverified = true
			}
			continue
		}
		if strings.HasPrefix(word, "--") {
			options.destructive, options.unknown = true, true
			continue
		}
		if shellOpaque(word) && (len(word) < 2 || word[0] != '-' || word[1] == '-') {
			options.unverified = true
		}
		if len(word) < 2 || word[0] != '-' {
			options.destructive = true
			continue
		}
	short:
		for offset := 1; offset < len(word); offset++ {
			if shellMarker(word[offset]) {
				options.unverified = true
			}
			switch word[offset] {
			case 'n':
				options.dryRun = true
			case 'd', 'x', 'X':
				options.destructive = true
			case 'f':
				options.force = true
			case 'i':
				options.interactive = true
			case 'e':
				if splittingExpansion(word[offset+1:]) {
					options.unverified = true
				}
				if offset+1 == len(word) && index+1 < len(args) {
					index++
					if splittingExpansion(args[index]) {
						options.unverified = true
					}
				}
				break short
			default:
				options.destructive, options.unknown = true, true
			}
		}
	}
	return options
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
				return []match{{action: "repository_routing_change", target: "git remote"}}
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
				return []match{{action: "repository_routing_change", target: "git config"}}
			}
			return nil
		}
		if !write && len(operands) == 1 {
			return nil
		}
		for _, word := range operands {
			if pushRoutingKey(word) {
				return []match{{action: "repository_routing_change", target: "git config"}}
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

const (
	branchCheckedOutElsewhere = "branch_checked_out_elsewhere"
	branchOwnershipUnverified = "branch_ownership_unverified"
)

func gitPush(command gitCommand, policy Policy, facts Facts) (string, string, string) {
	if !command.globalsSafe || command.name != "push" {
		return "", "", ""
	}
	var actions, refs, claims, claimedBranches []string
	remote := "origin"
	repositorySet := false
	for _, word := range command.args {
		switch {
		case word == "-f" || word == "--force" || word == "--force-with-lease" || word == "--force-if-includes" || strings.HasPrefix(word, "--force-with-lease="):
			actions = appendUnique(actions, "force_push")
		case strings.HasPrefix(word, "+"):
			actions = appendUnique(actions, "force_push")
			refs = append(refs, word)
		case word == "--tags" || word == "--follow-tags" || strings.HasPrefix(word, "refs/tags/"):
			actions = appendUnique(actions, "tag_or_release_push")
		case word == "--all" || word == "--mirror" || word == "--delete":
			actions = appendUnique(actions, "destructive_or_unverified_push")
		case strings.HasPrefix(word, "--repo="):
			if len(refs) > 0 {
				return "destructive_or_unverified_push", "git push", ""
			}
			remote = strings.TrimPrefix(word, "--repo=")
			repositorySet = true
		case word == "--repo":
			return "destructive_or_unverified_push", "git push", ""
		case word == "-u" || word == "--set-upstream":
			// This flag needs no operand with a refspec.
		case strings.HasPrefix(word, "-"):
			return "destructive_or_unverified_push", "git push", ""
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
		ref = strings.TrimPrefix(ref, "+")
		if parameterExpansion([]string{ref}) || strings.Contains(ref, opaqueCommand) || strings.Contains(ref, opaqueBacktick) || strings.ContainsAny(ref, "{*?[") {
			actions = appendUnique(actions, "push_unverified_ref")
			continue
		}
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
		if !facts.Repository.BranchWorktreesComplete {
			actions = appendUnique(actions, branchOwnershipUnverified)
		} else if paths := facts.Repository.BranchWorktrees[branch]; len(paths) > 0 {
			actions = appendUnique(actions, branchCheckedOutElsewhere)
			quoted := make([]string, len(paths))
			for i, path := range paths {
				quoted[i] = strconv.Quote(path)
			}
			claims = appendUnique(claims, fmt.Sprintf("%s checked out at %s", strconv.Quote(branch), strings.Join(quoted, ", ")))
			claimedBranches = appendUnique(claimedBranches, strconv.Quote(branch))
		}
		actions = branchPushAction(actions, policy, remote, branch, facts.Repository)
		if len(actions) > before {
			continue
		}
		if branch != current && !strings.HasPrefix(destination, "refs/heads/") {
			actions = appendUnique(actions, "push_unverified_ref")
		}
	}
	if len(actions) == 0 {
		return "", "", ""
	}
	target := "git push " + remote
	if len(claimedBranches) > 0 {
		target += " " + strings.Join(claimedBranches, ",")
	}
	return strings.Join(actions, ","), target, strings.Join(claims, "; ")
}

// NeedsBranchWorktrees uses the same parsed push plan as Decide. An incomplete
// claim set is the marker that a branch destination needs lazy discovery.
func NeedsBranchWorktrees(policy Policy, facts Facts) (bool, error) {
	match, err := classify(policy, facts)
	if err != nil {
		return false, err
	}
	for _, action := range strings.Split(match.action, ",") {
		if action == branchOwnershipUnverified {
			return true, nil
		}
	}
	return false, nil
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

func protectedConfigWrite(facts Facts) (string, error) {
	switch strings.ToLower(facts.ToolName) {
	case "edit", "write":
	default:
		return "", nil
	}
	var input struct {
		FilePath string `json:"file_path"`
		Path     string `json:"path"`
	}
	if err := json.Unmarshal(facts.ToolInput, &input); err != nil {
		return "", errors.New("Edit/Write tool_input must be a JSON object")
	}
	if input.FilePath != "" && input.Path != "" && input.FilePath != input.Path {
		return "", errors.New("Edit/Write tool_input has conflicting file paths")
	}
	path := input.FilePath
	if path == "" {
		path = input.Path
	}
	if path == "" || strings.ContainsRune(path, '\x00') {
		return "", errors.New("Edit/Write tool_input requires one valid file path")
	}
	rawPath := path
	path = normalizeConfigPath(path)
	if action := protectedConfigAction(path); action != "" {
		return action, nil
	}
	path, err := resolveConfigTarget(facts.Cwd, rawPath)
	if err != nil {
		return "", err
	}
	path = normalizeConfigPath(path)
	if action := protectedConfigAction(path); action != "" {
		return action, nil
	}
	if strings.TrimSpace(rawPath) != rawPath {
		return "", errors.New("Edit/Write tool_input requires one valid file path")
	}
	return "", nil
}

func protectedConfigAction(path string) string {
	if gitConfigPath(path) {
		return "repository_routing_change"
	}
	if agentConfigPath(path) {
		return "agent_config_change"
	}
	return ""
}

func resolveConfigTarget(cwd, target string) (string, error) {
	if absoluteConfigPath(target) || target == "~" || strings.HasPrefix(target, "~/") || strings.HasPrefix(target, "~\\") {
		return target, nil
	}
	target = strings.ReplaceAll(target, "\\", "/")
	cwd = strings.ReplaceAll(cwd, "\\", "/")
	if drive := windowsDrive(target); drive != "" {
		if windowsDrive(cwd) != drive {
			return "", errors.New("Edit/Write relative target has an ambiguous drive")
		}
		target = target[2:]
	}
	homeRelative := cwd == "~" || strings.HasPrefix(cwd, "~/")
	if !absoluteConfigPath(cwd) && !homeRelative {
		return "", errors.New("Edit/Write relative target requires an absolute working directory")
	}
	return filepath.Join(cwd, target), nil
}

func absoluteConfigPath(path string) bool {
	path = strings.ReplaceAll(path, "\\", "/")
	return strings.HasPrefix(path, "/") || len(path) >= 3 && path[2] == '/' && windowsDrive(path) != ""
}

func windowsDrive(path string) string {
	if len(path) < 2 || path[1] != ':' || path[0] < 'A' || path[0] > 'Z' && (path[0] < 'a' || path[0] > 'z') {
		return ""
	}
	return strings.ToLower(path[:1])
}

func normalizeConfigPath(path string) string {
	path = filepath.ToSlash(filepath.Clean(strings.ReplaceAll(path, "\\", "/")))
	parts := strings.Split(path, "/")
	for index, part := range parts {
		stream := 0
		if index == 0 && len(part) >= 2 && part[1] == ':' {
			stream = 2
		}
		if offset := strings.IndexRune(part[stream:], ':'); offset >= 0 {
			part = part[:stream+offset]
		}
		parts[index] = strings.TrimRight(part, ". ")
	}
	return cases.Fold().String(strings.Join(parts, "/"))
}

func gitConfigPath(path string) bool {
	parts := strings.Split(path, "/")
	for index, part := range parts {
		if part != ".git" || index+1 >= len(parts) {
			continue
		}
		rest := parts[index+1:]
		if rest[len(rest)-1] == "config.worktree" {
			return true
		}
		switch rest[0] {
		case "config":
			if len(rest) == 1 {
				return true
			}
		case "hooks":
			if len(rest) > 1 {
				return true
			}
		case "modules":
			if gitModuleConfigPath(rest[1:]) {
				return true
			}
		case "worktrees":
			if len(rest) > 1 && (rest[len(rest)-1] == "config" || rest[len(rest)-1] == "config.worktree") {
				return true
			}
		}
	}
	return parts[len(parts)-1] == ".gitconfig" ||
		len(parts) >= 3 && parts[len(parts)-3] == ".config" && parts[len(parts)-2] == "git" && parts[len(parts)-1] == "config"
}

func gitModuleConfigPath(parts []string) bool {
	if len(parts) >= 2 && parts[len(parts)-1] == "config" {
		return true
	}
	for index, part := range parts {
		if index > 0 && part == "hooks" && index+1 < len(parts) {
			return true
		}
	}
	return false
}

func agentConfigPath(path string) bool {
	parts := strings.Split(path, "/")
	if len(parts) < 2 {
		return false
	}
	parent, name := parts[len(parts)-2], parts[len(parts)-1]
	switch parent {
	case ".claude":
		return strings.HasPrefix(name, "settings") && strings.HasSuffix(name, ".json")
	case ".codex":
		return name == "config.toml"
	case "rules":
		return len(parts) >= 3 && parts[len(parts)-3] == ".codex" && strings.HasSuffix(name, ".rules")
	}
	return false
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

func deletionPaths(paths []string, facts Facts, afterDirectoryChange bool) (bool, error) {
	for _, value := range deletionOperands(paths) {
		if outsidePathAfterDirectoryChange(value, facts, afterDirectoryChange) {
			return true, nil
		}
	}
	return false, nil
}

func shellOpaque(word string) bool {
	return parameterExpansion([]string{word}) || strings.Contains(word, opaqueArgument)
}

func splittingExpansion(word string) bool {
	return strings.Contains(word, opaqueUnquotedExpansion)
}

func shellMarker(value byte) bool {
	return value == opaqueArgument[0] || value == opaqueExpansion[0] || value == opaqueUnquotedExpansion[0]
}

func parameterExpansion(words []string) bool {
	for _, word := range words {
		if strings.ContainsAny(word, opaqueExpansion+opaqueUnquotedExpansion) {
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

type PathOperationKind uint8

const (
	DirectoryChangeOperation PathOperationKind = iota
	DeletionOperation
)

type PathOperation struct {
	Kind    PathOperationKind
	Operand string
}

// PathOperations returns ordered directory-change and deletion operands using
// the same shell parsing as classification. It performs no filesystem I/O.
func PathOperations(facts Facts) []PathOperation {
	if deletionCall(facts) {
		var fields map[string]any
		if json.Unmarshal(facts.ToolInput, &fields) == nil {
			for _, key := range []string{"path", "file_path", "target"} {
				if value, ok := fields[key].(string); ok && value != "" {
					return []PathOperation{{Kind: DeletionOperation, Operand: value}}
				}
			}
		}
		return nil
	}
	command, ok, err := bashCommand(facts)
	if err != nil || !ok {
		return nil
	}
	return pathOperations(command, 0)
}

func PathOperands(facts Facts) (directories, deletions []string) {
	for _, operation := range PathOperations(facts) {
		if operation.Kind == DirectoryChangeOperation {
			directories = append(directories, operation.Operand)
		} else {
			deletions = append(deletions, operation.Operand)
		}
	}
	return directories, deletions
}

func pathOperations(command string, depth int) (operations []PathOperation) {
	if depth >= maxInlineNesting {
		return nil
	}
	for _, words := range splitCommands(command) {
		part, known := commandArgs(words)
		if !known || len(part) == 0 {
			continue
		}
		part = append([]string{program(part[0])}, part[1:]...)
		switch part[0] {
		case "cd", "pushd":
			operand, _, _ := directoryOperand(part)
			// An empty operand preserves a recognized but unresolved
			// destination for one-time approval accounting.
			operations = append(operations, PathOperation{Kind: DirectoryChangeOperation, Operand: operand})
		case "rm", "unlink":
			for _, operand := range deletionOperands(part[1:]) {
				operations = append(operations, PathOperation{Kind: DeletionOperation, Operand: operand})
			}
		case "git":
			if command := parseGit(part); command.name == "rm" {
				for _, operand := range deletionOperands(command.args) {
					operations = append(operations, PathOperation{Kind: DeletionOperation, Operand: operand})
				}
			}
		case "sh", "bash", "dash", "zsh", "fish", "ksh", "python", "python2", "python3", "pypy", "ruby", "perl", "node", "deno", "bun", "source", ".":
			payloads, _ := inlineScripts(part)
			for _, script := range payloads {
				operations = append(operations, pathOperations(script, depth+1)...)
			}
		}
	}
	return operations
}

func directoryOperand(part []string) (string, bool, bool) {
	part = withoutRedirections(part)
	for index := 1; index < len(part); index++ {
		word := part[index]
		if word == "--" {
			if index+1 < len(part) && index+2 == len(part) {
				return part[index+1], true, true
			}
			return "", false, false
		}
		if strings.HasPrefix(word, "-") && len(word) > 1 {
			continue
		}
		if index+1 != len(part) {
			return "", false, false
		}
		return word, true, true
	}
	return "", false, true
}

// withoutRedirections drops literal redirections such as >/dev/null and
// 2> log, which splitCommands marks with opaqueArgument. The same marker also
// stands for unusual whitespace, so a target with another marker or a ..
// segment stays and counts as an operand.
func withoutRedirections(words []string) []string {
	literal := func(word string) bool {
		if strings.ContainsAny(word, "\x00\x02\x03\x04(") {
			return false
		}
		for _, segment := range strings.FieldsFunc(word, func(r rune) bool { return r == '/' || r == '\\' }) {
			if segment == ".." {
				return false
			}
		}
		return true
	}
	out := make([]string, 0, len(words))
	for index := 0; index < len(words); index++ {
		operator, target, found := strings.Cut(words[index], opaqueArgument)
		target = strings.TrimLeft(target, opaqueArgument)
		if !found || strings.Trim(operator, "0123456789") != "" || !literal(target) {
			out = append(out, words[index])
			continue
		}
		if target == "" && index+1 < len(words) {
			if !literal(words[index+1]) {
				return append(out, words[index:]...)
			}
			index++
		}
	}
	return out
}

func deletionOperands(paths []string) []string {
	var operands []string
	options := true
	for _, value := range paths {
		if options && value == "--" {
			options = false
			continue
		}
		if options && strings.HasPrefix(value, "-") {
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
	key, _, _ := DirectoryResolutionTarget(cwd, path)
	keys := []string{key}
	if !DirectoryChainTrusted(facts) {
		keys = append(keys, key+OriginalCwdKey)
	}
	for _, key := range keys {
		candidates, ok := resolvedCandidates(facts.ResolvedDirectories, key)
		if !ok {
			return true
		}
		for _, resolved := range candidates {
			if !filepath.IsAbs(resolved.Logical) || !filepath.IsAbs(resolved.Physical) ||
				resolvedPathOutside(root, resolved.Logical) || resolvedPathOutside(root, resolved.Physical) {
				return true
			}
		}
	}
	return false
}

func outsidePath(path string, facts Facts) bool {
	return outsidePathAfterDirectoryChange(path, facts, false)
}

func outsidePathAfterDirectoryChange(path string, facts Facts, afterDirectoryChange bool) bool {
	afterDirectoryChange = afterDirectoryChange && DirectoryChainTrusted(facts)
	root := facts.Repository.ResolvedWorktree
	cwd := facts.Cwd
	if cwd == "" {
		cwd = facts.Repository.Worktree
	}
	if root == "" || cwd == "" || !filepath.IsAbs(root) || !filepath.IsAbs(cwd) || strings.ContainsAny(path, "\x00\x02\x03\x04*?[") || strings.HasPrefix(path, "~") {
		return true
	}
	if !afterDirectoryChange || filepath.IsAbs(path) {
		lexical := path
		if !filepath.IsAbs(lexical) {
			lexical = filepath.Join(cwd, lexical)
		}
		lexicalRoot := facts.Repository.Worktree
		if lexicalRoot == "" {
			lexicalRoot = cwd
		}
		if resolvedPathOutside(lexicalRoot, lexical) {
			return true
		}
	}
	key, _, _, leaf := DeletionResolutionTarget(cwd, path)
	keys := []string{key}
	if !DirectoryChainTrusted(facts) {
		keys = append(keys, key+OriginalCwdKey)
	}
	for _, key := range keys {
		candidates, ok := resolvedCandidates(facts.ResolvedDirectories, key)
		if !ok {
			return true
		}
		for _, resolved := range candidates {
			if !filepath.IsAbs(resolved.Logical) || !filepath.IsAbs(resolved.Physical) {
				return true
			}
			logical, physical := resolved.Logical, resolved.Physical
			if leaf != "" {
				logical = filepath.Join(logical, leaf)
				physical = filepath.Join(physical, leaf)
			}
			if resolvedPathOutside(root, logical) || resolvedPathOutside(root, physical) {
				return true
			}
		}
	}
	return false
}

// DeletionResolutionTarget returns one lookup key and the logical and physical
// paths to resolve. A trailing slash or /. makes the operand itself the target;
// otherwise deletion is controlled by its physical parent.
func DeletionResolutionTarget(cwd, operand string) (key, logicalPath, physicalPath, leaf string) {
	cwd, path := filepath.FromSlash(cwd), filepath.FromSlash(operand)
	if !filepath.IsAbs(path) {
		path = cwd + string(filepath.Separator) + path
	}
	parent := rawParentPath(path)
	return parent, filepath.Clean(parent), parent, rawLeafPath(path)
}

func rawLeafPath(path string) string {
	if strings.HasSuffix(path, "/") || strings.HasSuffix(path, string(filepath.Separator)) || strings.HasSuffix(path, "/.") || strings.HasSuffix(path, string(filepath.Separator)+".") {
		return ""
	}
	index := strings.LastIndex(path, string(filepath.Separator))
	if index < 0 {
		return path
	}
	return path[index+1:]
}

// DirectoryResolutionTarget returns a raw absolute key and the logical and
// physical paths for a directory-change operand.
func DirectoryResolutionTarget(cwd, operand string) (key, logicalPath, physicalPath string) {
	cwd, path := filepath.FromSlash(cwd), filepath.FromSlash(operand)
	if !filepath.IsAbs(path) {
		path = cwd + string(filepath.Separator) + path
	}
	return path, filepath.Clean(path), path
}

func cdpathSensitiveDirectoryChange(command string) bool {
	for _, words := range splitCommands(command) {
		part, known := commandArgs(words)
		if !known || len(part) == 0 {
			continue
		}
		switch program(part[0]) {
		case "cd", "pushd":
			operand, hasOperand, validOperand := directoryOperand(part)
			if validOperand && hasOperand && !cdpathExemptOperand(operand) {
				return true
			}
		}
	}
	return false
}

func cdpathExemptOperand(operand string) bool {
	operand = filepath.FromSlash(operand)
	return filepath.IsAbs(operand) || operand == "." || operand == ".." ||
		strings.HasPrefix(operand, "."+string(filepath.Separator)) ||
		strings.HasPrefix(operand, ".."+string(filepath.Separator))
}

// AmbientCDPATHTargetChangesDecision reports a CDPATH-dependent cd followed
// by another path operation. A read-only command after one cd does not depend
// on that target. The caller shell's exported environment is unavailable, so
// both a set and an unset hook CDPATH leave this evidence unverified.
func AmbientCDPATHTargetChangesDecision(facts Facts) bool {
	operations := PathOperations(facts)
	for index, operation := range operations {
		if operation.Kind == DirectoryChangeOperation && !cdpathExemptOperand(operation.Operand) && index+1 < len(operations) {
			return true
		}
	}
	return false
}

func mentionsCDPATH(command string) bool {
	for _, words := range splitCommands(command) {
		for index, word := range words {
			normalized := strings.ReplaceAll(strings.ToLower(word), "_", "")
			if strings.Contains(normalized, "cdpath") || strings.Contains(normalized, "cdablevars") {
				return true
			}
			if index > 0 && shortCDABLEVarsFlag(word) {
				switch program(words[index-1]) {
				case "set", "setopt", "sh", "bash", "dash", "zsh", "fish", "ksh":
					return true
				}
			}
		}
	}
	return false
}

func shortCDABLEVarsFlag(word string) bool {
	if len(word) < 2 || word[0] != '-' && word[0] != '+' || word[len(word)-1] != 'T' {
		return false
	}
	for index := 1; index < len(word)-1; index++ {
		if word[index] < 'A' || word[index] > 'Z' && word[index] < 'a' || word[index] > 'z' {
			return false
		}
	}
	return true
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

func sharedCheckoutText(command string) (gitCommand, bool) {
	fields := commandTextFields(command)
	for index := 0; index < len(fields); index++ {
		if program(fields[index]) != "git" {
			continue
		}
		end := index + 1
		for end < len(fields) && program(fields[end]) != "git" {
			end++
		}
		parsed := parseGitText(fields[index:end])
		if sharedCheckoutVerb(parsed) {
			return parsed, true
		}
		index = end - 1
	}
	return gitCommand{}, false
}

func relevantText(command string) bool {
	command = " " + strings.Join(commandTextFields(command), " ") + " "
	for _, value := range []string{"gh pr", "glab mr", "gh api", "glab api", "gh release", "glab release", "git push", "git branch", "git clean", "git worktree", " rm ", "curl ", "wget ", "slack", "webhook"} {
		if strings.Contains(command, value) {
			return true
		}
	}
	return false
}

func commandTextFields(command string) []string {
	command = strings.Map(func(char rune) rune {
		if unicode.IsSpace(char) || strings.ContainsRune("\"'`,;[]{}()&|<>", char) {
			return ' '
		}
		return char
	}, command)
	return strings.Fields(command)
}

// SHORTCUT: inspect at most 64 shell substitutions per simple command; more
// ask. Raise this only with a linear parser and bounded-CPU tests.
const maxOpaqueCommands = 64

// These markers preserve the distinction between literal arguments, shell
// expansions, and redirections. Unknown expansions must never become an
// ordinary command merely by hiding an unsupported intermediate program.
const (
	opaqueArgument          = "\x00"
	opaqueCommand           = "\x00("
	opaqueExpansion         = "\x02"
	opaqueBacktick          = "\x03"
	opaqueUnquotedExpansion = "\x04"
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
				word.WriteString(expansionMarker(inputRunes, index, true))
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
			word.WriteString(expansionMarker(inputRunes, index, false))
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
		if char == ' ' || char == '\t' {
			flushWord()
			continue
		}
		if unicode.IsSpace(char) {
			word.WriteString(opaqueArgument)
			continue
		}
		if strings.ContainsRune("{}()", char) {
			part, known := commandArgs(words)
			if known && len(part) > 0 {
				literal := false
				switch program(part[0]) {
				case "git":
					literal = strings.ContainsRune("{}", char) && parseGit(part).name == "push" && (word.Len() > 0 || index+1 < len(inputRunes) && !unicode.IsSpace(inputRunes[index+1]))
				case "gh":
					switch char {
					case '{':
						literal = len(words) > 0 && index+1 < len(inputRunes) && !unicode.IsSpace(inputRunes[index+1])
					case '}':
						literal = strings.Contains(word.String(), "{")
					case '(':
						literal = len(words) > 0 && index > 0 && !strings.ContainsRune("$<>", inputRunes[index-1])
					case ')':
						literal = strings.Contains(word.String(), "(")
					}
				}
				if literal {
					word.WriteRune(char)
					continue
				}
			}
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

// dynamicPullRequestRepo keeps an opaque pre-verb repository an ordinary
// unverified ask, but denies a gh command whose visible verb is merge.
func dynamicPullRequestRepo(rest []string, target string) []match {
	out := []match{{action: "unverified_shell", target: target}}
	if !strings.HasPrefix(target, "gh ") {
		return out
	}
	for index := 0; index < len(rest); index++ {
		word := rest[index]
		switch {
		case shellOpaque(word):
		case word == "-R" || word == "--repo":
			index++
		case strings.HasPrefix(word, "-R") || strings.HasPrefix(word, "--repo="):
		default:
			if word == "merge" {
				out = append(out, match{action: "pr_merge", target: target, pullRequest: &PullRequestMerge{}})
			}
			return out
		}
	}
	return out
}
