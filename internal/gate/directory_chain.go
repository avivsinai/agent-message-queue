package gate

import "strconv"

// OriginalCwdKey marks the original-cwd candidate for an uncertain operand.
// It is a map key, never a filesystem path.
const OriginalCwdKey = "\x00original"

// AlternateKey names another resolution recorded under one raw key. Two
// operations share a raw key when they run in different directories, as in
// rm -f x && cd sub && rm -f x. It is a map key, never a filesystem path.
func AlternateKey(key string, n int) string {
	return key + "\x00alternate" + strconv.Itoa(n)
}

// resolvedCandidates returns every resolution recorded under key.
func resolvedCandidates(directories map[string]ResolvedDirectory, key string) ([]ResolvedDirectory, bool) {
	first, ok := directories[key]
	if !ok {
		return nil, false
	}
	candidates := []ResolvedDirectory{first}
	for n := 1; ; n++ {
		next, ok := directories[AlternateKey(key, n)]
		if !ok {
			return candidates, true
		}
		candidates = append(candidates, next)
	}
}

// DirectoryChainTrusted reports whether later operands can rely on a cd's
// target. Only a top-level && chain of simple commands qualifies, and cd must
// run directly in that shell. Every other form keeps original-cwd evidence too.
func DirectoryChainTrusted(facts Facts) bool {
	if facts.directoryChain != 0 {
		return facts.directoryChain > 0
	}
	command, ok, err := bashCommand(facts)
	if err != nil || !ok {
		return false
	}
	var quote rune
	escaped := false
	runes := []rune(command)
	for index := 0; index < len(runes); index++ {
		char := runes[index]
		if escaped {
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
			} else if quote == '"' && (char == '`' || char == '$' && index+1 < len(runes) && runes[index+1] == '(') {
				return false
			}
			continue
		}
		switch char {
		case '\'', '"':
			quote = char
		case '&':
			if index+1 < len(runes) && runes[index+1] == '&' {
				index++
				continue
			}
			return false
		case ';', '|', '(', ')', '{', '}', '\n', '`':
			return false
		case '$':
			if index+1 < len(runes) && runes[index+1] == '(' {
				return false
			}
		}
	}
	for _, words := range splitCommands(command) {
		if len(words) == 0 {
			continue
		}
		// A wrapper (env, nice, sudo, timeout) runs its program in a child,
		// so check the wrapped program as well as the first word. enable -n
		// replaces the cd builtin with an external program.
		first := program(words[0])
		inner := first
		if part, known := commandArgs(words); known && len(part) > 0 {
			inner = program(part[0])
		}
		for _, name := range []string{first, inner} {
			switch name {
			case "if", "then", "elif", "else", "fi", "while", "until", "do", "done", "for", "case", "esac", "select", "function", "!",
				"pushd", "popd", "eval", "enable", "sh", "bash", "dash", "zsh", "fish", "ksh", "python", "python2", "python3", "pypy", "ruby", "perl", "node", "deno", "bun", "source", ".", "test", "[", "false":
				return false
			}
		}
		if inner == "cd" && first != "cd" && first != "builtin" && first != "command" {
			return false
		}
	}
	return true
}

// PathCommandsOnly reports whether every simple command is a directory change
// or a checked deletion, so no command can create a missing path component.
func PathCommandsOnly(facts Facts) bool {
	if deletionCall(facts) {
		return true
	}
	command, ok, err := bashCommand(facts)
	if err != nil || !ok {
		return false
	}
	for _, words := range splitCommands(command) {
		part, known := commandArgs(words)
		if !known || len(part) == 0 {
			return false
		}
		switch program(part[0]) {
		case "cd", "pushd", "rm", "unlink":
		case "git":
			if len(part) < 2 || part[1] != "rm" {
				return false
			}
		default:
			return false
		}
	}
	return true
}
