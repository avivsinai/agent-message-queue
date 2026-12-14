package gate

// OriginalCwdKey marks the original-cwd candidate for an uncertain operand.
// It is a map key, never a filesystem path.
const OriginalCwdKey = "\x00original"

// DirectoryChainTrusted reports whether later operands can rely on a cd's
// target. Only a top-level && chain of simple commands qualifies, and cd must
// run directly in that shell. Every other form keeps original-cwd evidence too.
func DirectoryChainTrusted(facts Facts) bool {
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
		first := program(words[0])
		switch first {
		case "if", "then", "elif", "else", "fi", "while", "until", "do", "done", "for", "case", "esac", "select", "function", "!",
			"pushd", "popd", "eval", "sh", "bash", "dash", "zsh", "fish", "ksh", "python", "python2", "python3", "pypy", "ruby", "perl", "node", "deno", "bun", "source", ".", "test", "[", "false":
			return false
		}
		part, known := commandArgs(words)
		if known && len(part) > 0 && program(part[0]) == "cd" && first != "cd" && first != "builtin" && first != "command" {
			return false
		}
	}
	return true
}
