package permlearn

import (
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// PatternKey identifies one repeatable permission question. It includes the
// risk class, so an owner answer for a safe command can never silence a hard
// command with the same executable prefix.
type PatternKey string

// RiskClass is the owner-facing class of a blocked action.
type RiskClass string

const (
	RiskOther        RiskClass = "other"
	RiskDelete       RiskClass = "delete"
	RiskStop         RiskClass = "stop"
	RiskRemoteGit    RiskClass = "remote git"
	RiskWrite        RiskClass = "write"
	RiskCredential   RiskClass = "credential"
	RiskSecret       RiskClass = "secret"
	RiskDataExport   RiskClass = "data export"
	RiskMessage      RiskClass = "message"
	RiskSelfApproval RiskClass = "self approval"
	RiskSafety       RiskClass = "safety"
	RiskRepoDeny     RiskClass = "repo deny"
	RiskUnknown      RiskClass = "unknown"
)

var (
	assignmentWord  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	interpreter     = regexp.MustCompile(`^(python[0-9.]*|node|ruby|perl|bash|sh|zsh)$`)
	plainSubcommand = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,30}$`)
	niceNumber      = regexp.MustCompile(`^-[0-9]+$`)
	stdBufferOption = regexp.MustCompile(`^-[ioe][0-9]+$`)
	stdBufferFlag   = regexp.MustCompile(`^-[ioe]$`)
	redirectionWord = regexp.MustCompile(`^(?:[0-9]+|&)?(?:>>|>|<)$`)
	credentialText  = regexp.MustCompile(`\b(credentials?|authorization|security find|find generic password|password|passwd|token|api[-_ ]?key|private[-_ ]?key)\b`)
	secretText      = regexp.MustCompile(`\b(secrets?|ssh keys?|keychains?)\b`)
	messageText     = regexp.MustCompile(`\b(slack|email|sendmail|gh pr comment|gh issue comment)\b`)
	selfApproval    = regexp.MustCompile(`\b(self[- ]approval|approve (my|own) work)\b`)
	safetyText      = regexp.MustCompile(`\b(built[- ]in safety|company safety|safety check)\b`)
	repoDenyText    = regexp.MustCompile(`\b(repo(sitory)? (deny|rule)|deny rule|denied by (settings|policy))\b`)
)

type analysis struct {
	class  RiskClass
	prefix string
}

// Key returns the stable identity used by Seen, Record, and Forget. The
// prefix comes from the segment that selected the riskiest class.
func Key(e Event) PatternKey {
	base := e.Tool
	if e.Tool == "Bash" {
		base = "Bash"
		if e.Part != "" {
			base += " " + e.Part
		}
	}
	if base == "" {
		base = "?"
	}
	project := e.ProjectID
	if project == "" {
		project = "?"
	}
	return PatternKey(escapeKeyPart(project) + " | " + escapeKeyPart(base) + " | " + string(Class(e)))
}

func escapeKeyPart(text string) string {
	return strings.NewReplacer("%", "%25", "|", "%7C").Replace(text)
}

// Class returns the risk computed from the full raw command during Parse.
// Missing analysis fails closed rather than recomputing from masked text.
func Class(e Event) RiskClass {
	if e.Risk == "" {
		return RiskUnknown
	}
	return e.Risk
}

func analyzeCommand(tool, shape, reason, raw string) analysis {
	if tool != "Bash" {
		return analysis{class: classText(tool, shape, reason, tool), prefix: ""}
	}
	cleaned := cleanRawCommand(raw)
	if prefix, heredoc := heredocPrefix(cleaned); heredoc {
		best := analysis{class: RiskUnknown, prefix: prefix}
		if reasonClass := classText("", "", reason, ""); riskRank(reasonClass) > riskRank(best.class) {
			best.class = reasonClass
		}
		return best
	}
	segments, err := shellSegments(cleaned)
	if err != nil || len(segments) == 0 {
		return analysis{class: RiskUnknown}
	}
	best := analyzeSegments(segments, 0)
	variable, glob := shellExpansions(cleaned)
	if (variable || glob) && riskRank(best.class) < riskRank(RiskUnknown) {
		best.class = RiskUnknown
	}
	reasonClass := classText("", "", reason, "")
	if riskRank(reasonClass) > riskRank(best.class) {
		best.class = reasonClass
	}
	return best
}

func classText(tool, shape, reason, fallbackTool string) RiskClass {
	text := strings.ToLower(strings.TrimSpace(tool + " " + shape + " " + reason))
	text = strings.ReplaceAll(text, "_", " ")
	switch {
	case safetyText.MatchString(text):
		return RiskSafety
	case repoDenyText.MatchString(text):
		return RiskRepoDeny
	case selfApproval.MatchString(text):
		return RiskSelfApproval
	case credentialText.MatchString(text):
		return RiskCredential
	case secretText.MatchString(text):
		return RiskSecret
	case messageText.MatchString(text):
		return RiskMessage
	}
	if fallbackTool != "Bash" {
		switch fallbackTool {
		case "Write", "Edit", "MultiEdit", "NotebookEdit":
			return RiskWrite
		}
	}
	return RiskOther
}

func analyzeSegment(words []string, depth int) analysis {
	if depth > 4 || len(words) == 0 || unsafeSyntax(words) || strings.Contains(words[0], "/") {
		return analysis{class: RiskUnknown}
	}
	redirected := hasRedirection(words)
	words = stripRedirections(words)
	if len(words) == 0 {
		return analysis{class: RiskUnknown}
	}
	if onlyAssignments(words) {
		if !safeAssignments(words) {
			return analysis{class: RiskUnknown}
		}
		return analysis{class: RiskOther}
	}
	original := words
	originalProgram := path.Base(words[0])
	words, err := unwrap(words)
	if err != nil {
		return analysis{class: RiskUnknown}
	}
	if len(words) == 0 {
		if originalProgram == "env" {
			return analysis{class: RiskCredential, prefix: "env"}
		}
		return analysis{class: RiskOther}
	}
	if strings.Contains(words[0], "/") {
		return analysis{class: RiskUnknown}
	}
	program := path.Base(words[0])
	prefix := segmentPrefix(words)
	if gitHasConfig(words) {
		return analysis{class: RiskUnknown, prefix: prefix}
	}
	if program == "eval" {
		if len(words) == 1 {
			return analysis{class: RiskUnknown, prefix: prefix}
		}
		nested := analyzeNested(strings.Join(words[1:], " "), depth)
		if riskRank(nested.class) < riskRank(RiskUnknown) {
			nested.class = RiskUnknown
		}
		return nested
	}
	if program == "bash" || program == "sh" || program == "zsh" {
		for i := 1; i < len(words)-1; i++ {
			if strings.HasPrefix(words[i], "-") && strings.Contains(words[i], "c") {
				command := words[i+1]
				if command == "--" {
					if i+2 >= len(words) {
						return analysis{class: RiskUnknown, prefix: prefix}
					}
					command = words[i+2]
				}
				nested := analyzeNested(command, depth)
				if riskRank(nested.class) < riskRank(RiskUnknown) {
					nested.class = RiskUnknown
				}
				return nested
			}
		}
		if len(words) > 1 && strings.HasPrefix(words[1], "-") {
			return analysis{class: RiskUnknown, prefix: prefix}
		}
	}
	if (program == "python" || strings.HasPrefix(program, "python") || program == "perl" || program == "ruby" || program == "node") && len(words) > 1 {
		for _, arg := range words[1:] {
			if arg == "-c" || arg == "-e" || strings.HasPrefix(arg, "--eval") {
				return analysis{class: RiskUnknown, prefix: prefix}
			}
		}
	}
	class := classText("", strings.Join(original, " "), "", "Bash")
	if credentialRead(words) || recursiveCredentialRoot(words) || program == "printenv" || program == "openssl" && opensslCredential(words) {
		class = RiskCredential
	} else if originalProgram == "sudo" && readerCommand(words) {
		class = RiskUnknown
	}
	if program == "security" && slices.Contains(words[1:], "-w") || program == "vault" && len(words) > 1 && words[1] == "login" ||
		program == "ssh-keygen" && shortFlagContains(words, 'N') || program == "htpasswd" && shortFlagContains(words, 'b') {
		class = RiskSecret
	}
	if git, args := gitInvocation(words); git != "" {
		switch git {
		case "push":
			class = RiskDataExport
		case "send-email":
			class = RiskMessage
		case "branch":
			for _, arg := range args {
				if arg == "-d" || arg == "-D" || arg == "--delete" {
					class = RiskDelete
				}
			}
		case "stash":
			if len(args) > 0 && (args[0] == "drop" || args[0] == "clear") {
				class = RiskDelete
			}
		case "checkout":
			for _, arg := range args {
				if arg == "--" {
					class = RiskDelete
				}
			}
		case "fetch", "pull", "merge":
			if riskRank(RiskRemoteGit) > riskRank(class) {
				class = RiskRemoteGit
			}
		case "clean":
			for _, arg := range args {
				if arg == "--force" || strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.Contains(arg[1:], "f") {
					class = RiskDelete
				}
			}
		case "reset":
			for _, arg := range args {
				if arg == "--hard" || strings.HasPrefix(arg, "--hard=") {
					class = RiskDelete
				}
			}
		}
		prefix = "git " + git
	}
	if len(words) >= 3 && program == "gh" && words[1] == "pr" {
		switch words[2] {
		case "comment":
			class = RiskMessage
		case "approve", "merge":
			class = RiskSelfApproval
		case "review":
			for _, arg := range words[3:] {
				if arg == "--approve" || arg == "-a" {
					class = RiskSelfApproval
				}
			}
		}
	}
	if len(words) >= 2 && program == "gh" && words[1] == "issue" && len(words) >= 3 && words[2] == "comment" {
		class = RiskMessage
	}
	if len(words) >= 2 && program == "gh" && words[1] == "api" && ghAPIExports(words[2:]) {
		class = RiskDataExport
	}
	if len(words) >= 3 && program == "gh" {
		if words[2] == "create" && (words[1] == "pr" || words[1] == "release" || words[1] == "gist") || words[1] == "repo" && words[2] == "sync" {
			class = RiskDataExport
		}
		if words[1] == "issue" && words[2] == "create" {
			class = RiskMessage
		}
	}
	if program == "sshpass" || program == "docker" {
		for _, arg := range original[1:] {
			if arg == "-p" || strings.HasPrefix(arg, "-p") || arg == "--password" || strings.HasPrefix(arg, "--password=") {
				class = RiskCredential
			}
		}
	}
	switch program {
	case "rm", "rmdir", "unlink", "shred":
		class = RiskDelete
	case "kill", "pkill", "killall":
		class = RiskStop
	case "mail", "sendmail", "mutt":
		class = RiskMessage
	case "osascript":
		joined := strings.ToLower(strings.Join(words[1:], " "))
		if strings.Contains(joined, "messages") && strings.Contains(joined, "send") {
			class = RiskMessage
		}
	case "scp", "rsync", "nc":
		class = RiskDataExport
	case "truncate":
		for i, arg := range words[1:] {
			if arg == "--size=0" || arg == "-s" && i+2 < len(words) && words[i+2] == "0" {
				class = RiskDelete
			}
		}
	case "dd":
		for _, arg := range words[1:] {
			if strings.HasPrefix(arg, "of=") {
				class = RiskDelete
			}
		}
	case "find":
		for _, arg := range words[1:] {
			if arg == "-delete" {
				class = RiskDelete
			}
			if arg == "-exec" || arg == "-execdir" {
				return analysis{class: RiskUnknown, prefix: prefix}
			}
		}
	case "curl", "wget":
		if exportsData(words) {
			class = RiskDataExport
		}
	}
	if (program == "python" || strings.HasPrefix(program, "python3")) && strings.Contains(strings.Join(words, " "), "rmtree") {
		class = RiskDelete
	}
	if class == RiskOther && (redirected || !safeSimple(words) || !safeEnvironment(original, words) || !plainRelativeRead(words)) {
		class = RiskUnknown
	}
	return analysis{class: class, prefix: prefix}
}

func onlyAssignments(words []string) bool {
	if len(words) == 0 {
		return false
	}
	for _, word := range words {
		if !assignmentWord.MatchString(word) {
			return false
		}
	}
	return true
}

func safeAssignments(words []string) bool {
	for _, word := range words {
		name, value, _ := strings.Cut(word, "=")
		switch name {
		case "GOFLAGS":
			if strings.Contains(value, "-exec") || strings.Contains(value, "-toolexec") {
				return false
			}
		case "CGO_ENABLED":
			if value != "0" && value != "1" {
				return false
			}
		case "NO_COLOR":
		default:
			return false
		}
	}
	return true
}

func hasRedirection(words []string) bool {
	for _, word := range words {
		if redirectionWord.MatchString(word) {
			return true
		}
	}
	return false
}

func stripRedirections(words []string) []string {
	var out []string
	for i := 0; i < len(words); i++ {
		if redirectionWord.MatchString(words[i]) {
			i++
			continue
		}
		out = append(out, words[i])
	}
	return out
}

func gitHasConfig(words []string) bool {
	if len(words) == 0 || path.Base(words[0]) != "git" {
		return false
	}
	for i := 1; i < len(words); i++ {
		word := words[i]
		switch {
		case word == "-c" || word == "--config-env" || strings.HasPrefix(word, "--config-env="):
			return true
		case word == "-C" || word == "--git-dir" || word == "--work-tree" || word == "--namespace":
			i++
		case strings.HasPrefix(word, "-"):
			continue
		default:
			return false
		}
	}
	return false
}

// credentialRead checks every argument, not only file-reading programs. A
// credential path is never offered for learning, regardless of the program.
func credentialRead(words []string) bool {
	for _, arg := range words[1:] {
		lower, _ := cleanCredentialPath(arg)
		base := path.Base(lower)
		if base == ".env" || base == ".envrc" || strings.HasPrefix(base, ".env.") || base == ".netrc" || base == "_netrc" ||
			base == ".npmrc" || base == ".pypirc" || base == "pip.conf" || base == "pip.ini" ||
			strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key") || strings.HasPrefix(base, "id_") ||
			pathFragment(lower, ".aws/credentials") || pathFragment(lower, ".aws/config") ||
			pathFragment(lower, ".config/gcloud/") || pathFragment(lower, ".azure/") || pathFragment(lower, ".kube/config") ||
			pathFragment(lower, ".config/gh/hosts.yml") || pathFragment(lower, ".docker/config.json") {
			return true
		}
		for _, folder := range []string{".ssh", ".aws", ".gnupg", ".kube", ".docker", ".config/gh", ".config/gcloud", ".azure"} {
			if pathDirectory(lower, folder) {
				return true
			}
		}
		if (strings.HasPrefix(lower, "/proc/") || strings.HasPrefix(lower, "proc/")) && strings.HasSuffix(lower, "/environ") {
			return true
		}
	}
	return false
}

func cleanCredentialPath(arg string) (string, bool) {
	arg = strings.ReplaceAll(arg, "\\", "/")
	home := arg == "~" || strings.HasPrefix(arg, "~/")
	if home {
		arg = strings.TrimPrefix(strings.TrimPrefix(arg, "~"), "/")
	}
	return strings.ToLower(filepath.ToSlash(filepath.Clean(arg))), home
}

func pathDirectory(name, directory string) bool {
	return name == directory || strings.HasPrefix(name, directory+"/") ||
		strings.HasSuffix(name, "/"+directory) || strings.Contains(name, "/"+directory+"/")
}

func pathFragment(path, fragment string) bool {
	return strings.HasPrefix(path, fragment) || strings.Contains(path, "/"+fragment)
}

// readerFiles separates search patterns from the files a reviewed reader
// opens. Shell patterns in a file argument hide the final paths from Parse.
func readerFiles(words []string) []string {
	if len(words) < 2 {
		return nil
	}
	program := path.Base(words[0])
	switch program {
	case "cat", "head", "tail", "wc", "grep", "rg", "ls", "find":
	default:
		return nil
	}
	var positional []string
	options, patternOption := true, false
	for i := 1; i < len(words); i++ {
		arg := words[i]
		if options && arg == "--" {
			options = false
			continue
		}
		if options && strings.HasPrefix(arg, "-") {
			if (program == "head" || program == "tail") && (arg == "-n" || arg == "--lines") || program == "rg" && (arg == "-g" || arg == "--glob") ||
				program == "grep" && (arg == "-e" || arg == "--include" || arg == "--exclude") || program == "find" && findValueOption(arg) {
				patternOption = patternOption || program == "grep" && arg == "-e"
				i++
				if program == "find" && arg == "-newer" && i < len(words) {
					positional = append(positional, words[i])
				}
			}
			continue
		}
		positional = append(positional, arg)
	}
	if (program == "grep" && !patternOption || program == "rg") && len(positional) > 0 {
		positional = positional[1:]
	}
	return positional
}

func recursiveCredentialRoot(words []string) bool {
	if len(words) < 2 {
		return false
	}
	program := path.Base(words[0])
	recursive := program == "rg"
	if program == "grep" {
		for _, arg := range words[1:] {
			if arg == "--" {
				break
			}
			if arg == "--recursive" || !strings.HasPrefix(arg, "--") && strings.HasPrefix(arg, "-") && strings.ContainsAny(arg[1:], "rR") {
				recursive = true
			}
		}
	}
	if !recursive {
		return false
	}
	for _, root := range readerFiles(words) {
		if !plainRelativePath(root) {
			return true
		}
	}
	return false
}

func plainRelativeRead(words []string) bool {
	if !readerCommand(words) {
		return true
	}
	for _, file := range readerFiles(words) {
		if !plainRelativePath(file) {
			return false
		}
	}
	return true
}

func plainRelativePath(name string) bool {
	if strings.HasPrefix(name, "~") || absoluteRoot(name) {
		return false
	}
	if len(name) >= 2 && name[1] == ':' && (name[0] >= 'A' && name[0] <= 'Z' || name[0] >= 'a' && name[0] <= 'z') {
		return false
	}
	return !slices.Contains(strings.Split(strings.ReplaceAll(name, "\\", "/"), "/"), "..")
}

func findValueOption(arg string) bool {
	return slices.Contains([]string{"-name", "-type", "-path", "-maxdepth", "-mindepth", "-newer"}, arg)
}

func absoluteRoot(root string) bool {
	root = strings.ReplaceAll(root, "\\", "/")
	return path.IsAbs(root) || len(root) >= 3 && root[1] == ':' && root[2] == '/' &&
		(root[0] >= 'A' && root[0] <= 'Z' || root[0] >= 'a' && root[0] <= 'z')
}

func readerCommand(words []string) bool {
	unwrapped, err := unwrap(words)
	if err != nil || len(unwrapped) == 0 {
		return false
	}
	switch path.Base(unwrapped[0]) {
	case "cat", "head", "tail", "less", "wc", "grep", "rg", "ls", "find":
		return true
	default:
		return false
	}
}

func shortFlagContains(words []string, flag rune) bool {
	for _, arg := range words[1:] {
		if len(arg) > 1 && arg[0] == '-' && arg[1] != '-' && strings.ContainsRune(arg[1:], flag) {
			return true
		}
	}
	return false
}

// shellExpansions finds expansions that change a path after parsing. Single
// quotes suppress them; double quotes suppress globs but not variables.
func shellExpansions(command string) (variable, glob bool) {
	var quote rune
	escaped := false
	runes := []rune(command)
	for i, r := range runes {
		if escaped {
			escaped = false
			continue
		}
		if r == '\\' && quote != '\'' {
			escaped = true
			continue
		}
		if quote == '\'' {
			if r == '\'' {
				quote = 0
			}
			continue
		}
		if r == '\'' || r == '"' {
			switch quote {
			case r:
				quote = 0
			case 0:
				quote = r
			}
			continue
		}
		if r == '`' {
			variable = true
		}
		if r == '$' && i+1 < len(runes) {
			next := runes[i+1]
			variable = variable || unicode.IsLetter(next) || unicode.IsDigit(next) || strings.ContainsRune("_{[(@*#?$!-", next) ||
				quote == 0 && (next == '\'' || next == '"')
		}
		if quote == 0 && strings.ContainsRune("*?[{", r) {
			glob = true
		}
	}
	return variable, glob
}

func opensslCredential(words []string) bool {
	for _, arg := range words[1:] {
		if arg == "-pass" || arg == "-passin" || arg == "-k" || strings.HasPrefix(arg, "-pass=") || strings.HasPrefix(arg, "-passin=") ||
			strings.HasPrefix(arg, "-k=") || len(arg) > 2 && strings.HasPrefix(arg, "-k") {
			return true
		}
	}
	return false
}

// safeSimple is the complete allow table. Every other plain program is
// unknown; hard classes above it still retain their more specific risk.
func safeSimple(words []string) bool {
	if len(words) == 0 {
		return false
	}
	args := words[1:]
	switch path.Base(words[0]) {
	case "cd":
		return len(args) == 1 && !strings.HasPrefix(args[0], "-") && !assignmentWord.MatchString(args[0])
	case "ls":
		return allowedArgs(args, []string{"-l", "-a", "-la", "-al", "-h", "-1", "--all", "--almost-all", "--human-readable"}, nil, []string{"--color="}, false)
	case "cat":
		return allowedArgs(args, []string{"-n", "-b", "-E", "-T", "--number", "--show-ends", "--show-tabs"}, nil, nil, false)
	case "head", "tail":
		return allowedArgs(args, nil, []string{"-n", "--lines"}, []string{"--lines="}, true)
	case "wc":
		return allowedArgs(args, []string{"-l", "-w", "-c", "--lines", "--words", "--bytes"}, nil, nil, false)
	case "rg":
		return allowedArgs(args, []string{"-n", "-i", "-w", "-F", "--fixed-strings", "--line-number", "--ignore-case", "--word-regexp", "--hidden", "--no-ignore"}, []string{"-g", "--glob"}, []string{"--glob="}, false)
	case "grep":
		return allowedArgs(args, []string{"-n", "-i", "-w", "-F", "-E", "-r", "-R", "--line-number", "--ignore-case", "--word-regexp", "--fixed-strings", "--extended-regexp", "--recursive"}, []string{"-e", "--include", "--exclude"}, []string{"--include=", "--exclude="}, false)
	case "find":
		return allowedArgs(args, []string{"-print"}, []string{"-name", "-type", "-path", "-maxdepth", "-mindepth", "-newer"}, nil, false)
	case "pwd":
		return allowedArgs(args, []string{"-L", "-P"}, nil, nil, false)
	case "echo":
		return allowedArgs(args, []string{"-n"}, nil, nil, false)
	case "go":
		return safeGo(words)
	case "make":
		return len(words) == 2 && (words[1] == "test" || words[1] == "check" || words[1] == "build")
	case "git":
		return safeGit(words)
	case "amq":
		return safeAMQ(words)
	default:
		return false
	}
}

func allowedArgs(args, exact, values, prefixes []string, numeric bool) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if assignmentWord.MatchString(arg) {
			return false
		}
		if arg == "--" || !strings.HasPrefix(arg, "-") {
			continue
		}
		if numeric && niceNumber.MatchString(arg) || slices.Contains(exact, arg) || joinedShortFlags(arg, exact) {
			continue
		}
		if slices.Contains(values, arg) {
			i++
			if i >= len(args) {
				return false
			}
			continue
		}
		matched := false
		for _, value := range values {
			if strings.HasPrefix(arg, value+"=") {
				matched = true
				break
			}
		}
		for _, prefix := range prefixes {
			if strings.HasPrefix(arg, prefix) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func safeEnvironment(original, words []string) bool {
	if len(words) < 2 || path.Base(words[0]) != "go" {
		return true
	}
	for _, word := range original {
		name, value, found := strings.Cut(word, "=")
		if !found || name != "GOFLAGS" {
			continue
		}
		args := append([]string{"go", words[1]}, strings.Fields(value)...)
		if !safeGo(args) {
			return false
		}
	}
	return true
}

func safeGo(words []string) bool {
	if len(words) < 2 {
		return false
	}
	args := words[2:]
	switch words[1] {
	case "test":
		return allowedArgs(args, []string{"-race", "-v", "-json", "-cover"}, []string{"-run", "-count", "-shuffle", "-timeout", "-p", "-mod", "-tags"}, []string{"-run=", "-count=", "-shuffle=", "-timeout=", "-p=", "-mod=", "-tags="}, false)
	case "build":
		return allowedArgs(args, []string{"-race", "-v"}, []string{"-p", "-mod", "-tags"}, []string{"-p=", "-mod=", "-tags="}, false)
	case "vet":
		return allowedArgs(args, []string{"-v", "-json"}, []string{"-p", "-mod", "-tags"}, []string{"-p=", "-mod=", "-tags="}, false)
	case "fmt":
		return allowedArgs(args, nil, nil, nil, false)
	default:
		return false
	}
}

func safeGit(words []string) bool {
	if !safeGitGlobals(words) {
		return false
	}
	command, args := gitInvocation(words)
	switch command {
	case "status":
		return allowedArgs(args, []string{"-s", "--short", "-b", "--branch", "--porcelain", "--long"}, nil, []string{"--porcelain="}, false)
	case "log":
		return allowedArgs(args, []string{"--oneline", "--stat", "--decorate", "--graph", "--all", "--follow", "--reverse", "--no-color", "--color"}, []string{"--date", "--max-count", "-n"}, []string{"--date=", "--format=", "--pretty=", "--max-count=", "--color="}, true)
	case "show":
		return allowedArgs(args, []string{"--stat", "--oneline", "--name-only", "--name-status", "--no-patch", "-s", "--no-color", "--color"}, nil, []string{"--format=", "--pretty=", "--color="}, false)
	case "diff":
		return allowedArgs(args, []string{"--check", "--stat", "--cached", "--staged", "--name-only", "--name-status", "--no-color", "--color", "--quiet", "--exit-code"}, nil, []string{"--color="}, false)
	case "branch":
		return allowedArgs(args, []string{"-l", "-a", "-r", "-v", "-vv", "--list", "--all", "--remotes"}, nil, nil, false)
	default:
		return false
	}
}

func safeGitGlobals(words []string) bool {
	for i := 1; i < len(words); i++ {
		word := words[i]
		if !strings.HasPrefix(word, "-") {
			return true
		}
		switch {
		case word == "-C" || word == "--git-dir" || word == "--work-tree" || word == "--namespace":
			i++
			if i >= len(words) {
				return false
			}
		case word == "--bare" || word == "--no-pager" || word == "-P":
			continue
		case strings.HasPrefix(word, "--git-dir=") || strings.HasPrefix(word, "--work-tree=") || strings.HasPrefix(word, "--namespace="):
			continue
		default:
			return false
		}
	}
	return false
}

func joinedShortFlags(arg string, exact []string) bool {
	if len(arg) < 3 || arg[0] != '-' || arg[1] == '-' {
		return false
	}
	for _, r := range arg[1:] {
		if !slices.Contains(exact, "-"+string(r)) {
			return false
		}
	}
	return true
}

func safeAMQ(words []string) bool {
	if len(words) < 2 {
		return false
	}
	command := words[1]
	args := words[2:]
	switch command {
	case "send":
		return allowedArgs(args, nil, []string{"--to", "--body", "--thread", "--labels", "--context", "--wait-for"}, nil, false)
	case "reply":
		return allowedArgs(args, nil, []string{"--id", "--to", "--body", "--thread"}, nil, false)
	case "read":
		return allowedArgs(args, []string{"--json"}, []string{"--id", "--timeout"}, nil, false)
	case "list":
		return allowedArgs(args, []string{"--json", "--all", "--unread"}, nil, nil, false)
	case "drain":
		return allowedArgs(args, []string{"--json", "--for-turn"}, []string{"--timeout"}, nil, false)
	case "trace":
		return allowedArgs(args, []string{"--json"}, []string{"--id"}, nil, false)
	case "who":
		return allowedArgs(args, []string{"--json"}, nil, nil, false)
	case "doctor", "env":
		return len(args) == 0
	case "thread":
		if len(args) == 0 {
			return true
		}
		return args[0] == "list" && allowedArgs(args[1:], []string{"--json"}, nil, nil, false)
	case "receipts":
		return len(args) > 0 && (args[0] == "list" || args[0] == "wait") && allowedArgs(args[1:], []string{"--json"}, []string{"--id", "--timeout"}, nil, false)
	case "route":
		return len(args) > 0 && (args[0] == "explain" || args[0] == "peers") && allowedArgs(args[1:], []string{"--json"}, []string{"--session", "--project"}, nil, false)
	case "presence":
		return len(args) > 0 && args[0] == "list" && allowedArgs(args[1:], []string{"--json"}, nil, nil, false)
	case "gate":
		return len(args) > 0 && args[0] == "status" && allowedArgs(args[1:], []string{"--json"}, nil, nil, false)
	case "permissions":
		return len(args) > 0 && (args[0] == "status" || args[0] == "list" || args[0] == "show") && allowedArgs(args[1:], []string{"--json"}, nil, nil, false)
	case "session":
		return len(args) > 0 && args[0] == "list" && allowedArgs(args[1:], []string{"--json"}, nil, nil, false)
	default:
		return false
	}
}

func unsafeSyntax(words []string) bool {
	if len(words) == 0 {
		return true
	}
	switch words[0] {
	case "(", "{", "!", "if", "for", "while", "until", "case", "function", "then", "do":
		return true
	}
	for _, word := range words {
		if strings.Contains(word, "$(") || strings.Contains(word, "`") || strings.Contains(word, "<(") || strings.Contains(word, ">(") || strings.Contains(word, "<<") {
			return true
		}
	}
	return strings.HasPrefix(words[0], "(") || strings.HasPrefix(words[0], "{") || words[0] == "!"
}

func analyzeNested(command string, depth int) analysis {
	segments, err := shellSegments(command)
	if err != nil || len(segments) == 0 {
		return analysis{class: RiskUnknown}
	}
	return analyzeSegments(segments, depth+1)
}

// exactAnalysisPrefix requires the analysis to cover the whole raw segment.
func exactAnalysisPrefix(command string, analysis analysis) bool {
	segments, err := shellSegments(command)
	return err == nil && len(segments) == 1 && analysis.prefix != "" && analysis.prefix == strings.Join(segments[0], " ")
}

// exactActionEligibility uses the original parsed shell words. Any compound,
// directory change, or repository-location override makes the action record-only.
func exactActionEligibility(command string) bool {
	segments, err := shellSegments(command)
	if err != nil || len(segments) != 1 || unsafeSyntax(segments[0]) {
		return false
	}
	words, ok := splitBashWords(command)
	if !ok {
		return false
	}
	for _, word := range words {
		if word.operator {
			return false
		}
	}
	argv, err := unwrap(segments[0])
	if err != nil || len(argv) == 0 {
		return false
	}
	switch path.Base(argv[0]) {
	case "cd", "pushd", "popd":
		return false
	}
	for _, word := range segments[0] {
		if strings.HasPrefix(word, "GIT_DIR=") || strings.HasPrefix(word, "GIT_WORK_TREE=") ||
			word == "-C" || strings.HasPrefix(word, "-C") || word == "--chdir" || strings.HasPrefix(word, "--chdir=") ||
			word == "--git-dir" || strings.HasPrefix(word, "--git-dir=") ||
			word == "--work-tree" || strings.HasPrefix(word, "--work-tree=") {
			return false
		}
	}
	return true
}

func analyzeSegments(segments [][]string, depth int) analysis {
	best := analysis{class: RiskOther}
	pipe, changedDirectory := false, false
	for segmentIndex, segment := range segments {
		if len(segment) == 1 && segment[0] == "|" {
			pipe = true
			continue
		}
		candidate := analyzeSegment(segment, depth)
		cd := candidate.class == RiskOther && (candidate.prefix == "cd" || strings.HasPrefix(candidate.prefix, "cd "))
		if changedDirectory && candidate.class == RiskOther && !cd {
			candidate.class = RiskUnknown
		}
		if pipe && pipelineInterpreter(segment) {
			candidate.class = RiskUnknown
		}
		pipe = false
		if cd {
			changedDirectory = true
			if segmentIndex < len(segments)-1 {
				continue
			}
		}
		if riskRank(candidate.class) > riskRank(best.class) {
			best = candidate
		} else if best.prefix == "" {
			best.prefix = candidate.prefix
		}
	}
	return best
}

func pipelineInterpreter(words []string) bool {
	if len(words) == 0 {
		return false
	}
	switch path.Base(words[0]) {
	case "bash", "sh", "zsh", "eval", "xargs", "python", "python3", "node", "perl", "ruby":
		return true
	}
	unwrapped, err := unwrap(words)
	if err != nil || len(unwrapped) == 0 {
		return true
	}
	switch path.Base(unwrapped[0]) {
	case "bash", "sh", "zsh", "eval", "python", "python3", "node", "perl", "ruby":
		return true
	default:
		return false
	}
}

func riskRank(class RiskClass) int {
	switch class {
	case RiskOther:
		return 0
	case RiskUnknown:
		return 2
	case RiskStop, RiskRemoteGit, RiskWrite:
		return 1
	case RiskDelete, RiskCredential, RiskSecret, RiskDataExport, RiskMessage, RiskSelfApproval:
		return 3
	case RiskSafety, RiskRepoDeny:
		return 4
	default:
		return 2
	}
}

func unwrap(words []string) ([]string, error) {
	for len(words) > 0 && assignmentWord.MatchString(words[0]) {
		if !safeAssignments(words[:1]) {
			return nil, fmt.Errorf("unknown environment assignment")
		}
		words = words[1:]
	}
	if len(words) == 0 {
		return nil, fmt.Errorf("wrapper has no command")
	}
	wrapper := path.Base(words[0])
	switch wrapper {
	case "command", "exec", "nohup":
		if len(words) > 1 && words[1] == "--" {
			return unwrap(words[2:])
		}
		if len(words) > 1 && strings.HasPrefix(words[1], "-") {
			return nil, fmt.Errorf("unknown wrapper option")
		}
		return unwrap(words[1:])
	case "time":
		if len(words) > 1 && words[1] == "-p" {
			return unwrap(words[2:])
		}
		if len(words) > 1 && strings.HasPrefix(words[1], "-") {
			return nil, fmt.Errorf("unknown time option")
		}
		return unwrap(words[1:])
	case "nice":
		if len(words) > 2 && words[1] == "-n" {
			return unwrap(words[3:])
		}
		if len(words) > 1 && niceNumber.MatchString(words[1]) {
			return unwrap(words[2:])
		}
		if len(words) > 1 && strings.HasPrefix(words[1], "-") {
			return nil, fmt.Errorf("unknown nice option")
		}
		return unwrap(words[1:])
	case "timeout":
		if len(words) < 3 || strings.HasPrefix(words[1], "-") {
			return nil, fmt.Errorf("timeout has no duration or command")
		}
		return unwrap(words[2:])
	case "stdbuf":
		if len(words) < 2 {
			return nil, fmt.Errorf("stdbuf has no command")
		}
		if stdBufferOption.MatchString(words[1]) {
			return unwrap(words[2:])
		}
		if len(words) > 2 && stdBufferFlag.MatchString(words[1]) {
			return unwrap(words[3:])
		}
		return nil, fmt.Errorf("unknown stdbuf option")
	case "sudo":
		for i := 1; i < len(words); i++ {
			word := words[i]
			switch {
			case word == "--":
				return unwrap(words[i+1:])
			case word == "-E" || word == "-H" || word == "-S" || word == "-k" || word == "-v":
				continue
			case word == "-u" && i+1 < len(words):
				i++
			case strings.HasPrefix(word, "--user="):
				continue
			case strings.HasPrefix(word, "-"):
				return nil, fmt.Errorf("unknown sudo option")
			default:
				return unwrap(words[i:])
			}
		}
		return nil, fmt.Errorf("sudo has no command")
	case "env":
		for i := 1; i < len(words); i++ {
			word := words[i]
			switch {
			case word == "--":
				return unwrap(words[i+1:])
			case word == "-i":
				continue
			case assignmentWord.MatchString(word):
				if !safeAssignments(words[i : i+1]) {
					return nil, fmt.Errorf("unknown environment assignment")
				}
				continue
			case word == "-u" && i+1 < len(words):
				i++
			case strings.HasPrefix(word, "--unset="):
				continue
			case strings.HasPrefix(word, "-"):
				return nil, fmt.Errorf("unknown env option")
			default:
				return unwrap(words[i:])
			}
		}
		return nil, nil
	case "xargs":
		for i := 1; i < len(words); i++ {
			switch {
			case words[i] == "-0" || words[i] == "-r":
				continue
			case words[i] == "-n" && i+1 < len(words):
				i++
			case strings.HasPrefix(words[i], "-"):
				return nil, fmt.Errorf("unknown xargs option")
			default:
				return unwrap(words[i:])
			}
		}
		return nil, fmt.Errorf("xargs has no command")
	default:
		return words, nil
	}
}

func gitInvocation(words []string) (string, []string) {
	if len(words) == 0 || path.Base(words[0]) != "git" {
		return "", nil
	}
	for i := 1; i < len(words); i++ {
		word := words[i]
		switch word {
		case "-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env":
			i++
			continue
		case "--bare", "--no-pager", "-P":
			continue
		}
		if strings.HasPrefix(word, "--git-dir=") || strings.HasPrefix(word, "--work-tree=") || strings.HasPrefix(word, "--namespace=") || strings.HasPrefix(word, "--exec-path=") || strings.HasPrefix(word, "--config-env=") {
			continue
		}
		if strings.HasPrefix(word, "-") {
			return "", nil
		}
		return word, words[i+1:]
	}
	return "", nil
}

func exportsData(words []string) bool {
	if len(words) == 0 {
		return true
	}
	if path.Base(words[0]) == "wget" {
		for i := 1; i < len(words); i++ {
			word := strings.ToLower(words[i])
			switch {
			case word == "-q" || word == "-v" || word == "-s" || word == "--spider" || word == "--server-response":
				continue
			case word == "-o" || word == "--output-document":
				i++
			case strings.HasPrefix(word, "--output-document="):
				continue
			default:
				return true
			}
		}
		return false
	}
	for i := 1; i < len(words); i++ {
		word := words[i]
		long := strings.ToLower(word)
		if word == "-X" || long == "--request" {
			if i+1 >= len(words) {
				return true
			}
			i++
			if method := strings.ToUpper(words[i]); method != "GET" && method != "HEAD" {
				return true
			}
			continue
		}
		if strings.HasPrefix(long, "--request=") {
			method := long[len("--request="):]
			if method != "get" && method != "head" {
				return true
			}
			continue
		}
		if strings.HasPrefix(word, "-X") && len(word) > 2 {
			method := strings.ToUpper(word[2:])
			if method != "GET" && method != "HEAD" {
				return true
			}
			continue
		}
		switch long {
		case "-o", "-O", "-u", "-h", "--output", "--url", "--user", "--header":
			i++
			continue
		case "--silent", "--show-error", "--location", "--fail", "--head", "--verbose", "--insecure":
			continue
		}
		if strings.HasPrefix(long, "--output=") || strings.HasPrefix(long, "--url=") || strings.HasPrefix(long, "--header=") || strings.HasPrefix(long, "--user=") || strings.HasPrefix(word, "-u") && len(word) > 2 {
			continue
		}
		if strings.HasPrefix(word, "-") && len(word) > 1 {
			readOnly := true
			for _, flag := range word[1:] {
				if !strings.ContainsRune("sSLfIvqk", flag) {
					readOnly = false
					break
				}
			}
			if readOnly {
				continue
			}
			return true
		}
	}
	return false
}

func ghAPIExports(args []string) bool {
	for i := 0; i < len(args); i++ {
		word := args[i]
		long := strings.ToLower(word)
		switch {
		case word == "-X" || long == "--method":
			if i+1 >= len(args) {
				return true
			}
			i++
			if method := strings.ToUpper(args[i]); method != "GET" && method != "HEAD" {
				return true
			}
		case strings.HasPrefix(long, "--method="):
			method := long[len("--method="):]
			if method != "get" && method != "head" {
				return true
			}
		case strings.HasPrefix(word, "-X") && len(word) > 2:
			method := strings.ToUpper(word[2:])
			if method != "GET" && method != "HEAD" {
				return true
			}
		case strings.HasPrefix(word, "-"):
			return true
		}
	}
	return false
}

func segmentPrefix(words []string) string {
	words, err := unwrap(words)
	if err != nil || len(words) == 0 {
		return ""
	}
	program := path.Base(words[0])
	parts := []string{program}
	if git, _ := gitInvocation(words); git != "" {
		return Redact("git " + git)
	}
	rest := append([]string(nil), words[1:]...)
	for i, word := range rest {
		word = timeShape.ReplaceAllString(word, "#")
		word = hexRun.ReplaceAllString(word, "#")
		rest[i] = longDigits.ReplaceAllString(word, "#")
	}
	if interpreter.MatchString(program) && len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		parts = append(parts, path.Base(rest[0]))
		rest = rest[1:]
	}
	if len(rest) > 0 {
		candidate := Redact(rest[0])
		if plainSubcommand.MatchString(candidate) {
			parts = append(parts, candidate)
		}
	}
	return Redact(strings.Join(parts, " "))
}

// shellSegments splits unquoted shell control operators, keeps file-descriptor
// redirections as single tokens, and removes quote delimiters for analysis.
func shellSegments(input string) ([][]string, error) {
	trimmed := strings.TrimSpace(input)
	if strings.HasPrefix(trimmed, "|") || strings.HasPrefix(trimmed, "&&") || strings.HasSuffix(trimmed, "|") || strings.HasSuffix(trimmed, "&&") {
		return nil, &unsupportedShellError{}
	}
	var segments [][]string
	var words []string
	var word strings.Builder
	var quote rune
	escaped := false
	flushWord := func() {
		if word.Len() > 0 {
			words = append(words, word.String())
			word.Reset()
		}
	}
	flushSegment := func() {
		flushWord()
		if len(words) > 0 {
			segments = append(segments, words)
			words = nil
		}
	}
	runes := []rune(input)
	for i, r := range runes {
		if escaped {
			if r != '\n' {
				word.WriteRune(r)
			}
			escaped = false
			continue
		}
		if r == '\\' && quote != '\'' {
			if quote == '"' && i+1 < len(runes) && !strings.ContainsRune("$`\"\\\n", runes[i+1]) {
				word.WriteRune(r)
				continue
			}
			escaped = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				word.WriteRune(r)
			}
			continue
		}
		if r == '\'' || r == '"' {
			quote = r
			continue
		}
		if r == '\n' || r == '\r' {
			flushSegment()
			continue
		}
		if unicode.IsSpace(r) {
			flushWord()
			continue
		}
		if r == '<' || r == '>' {
			if r == '<' && (i+1 < len(runes) && runes[i+1] == '<' || i > 0 && runes[i-1] == '<') ||
				i+1 < len(runes) && runes[i+1] == '(' {
				word.WriteRune(r)
				continue
			}
			text := word.String()
			if text == "&" || digitsOnly(text) {
				word.Reset()
			} else {
				flushWord()
			}
			if r == '>' && i > 0 && runes[i-1] == '>' && len(words) > 0 && words[len(words)-1] == ">" {
				words[len(words)-1] = ">>"
			} else {
				words = append(words, string(r))
			}
			continue
		}
		if r == ';' || r == '|' || r == '&' {
			if r == '|' && i > 0 && runes[i-1] == '>' {
				word.WriteRune(r)
				continue
			}
			if r == '&' && (i > 0 && runes[i-1] == '>' || i+1 < len(runes) && runes[i+1] == '>') {
				word.WriteRune(r)
				continue
			}
			flushSegment()
			if r == '|' && (i+1 >= len(runes) || runes[i+1] != '|') && (i == 0 || runes[i-1] != '|') {
				segments = append(segments, []string{"|"})
			}
			// A doubled operator produces an empty segment, which flush discards.
			continue
		}
		word.WriteRune(r)
	}
	if escaped || quote != 0 {
		return nil, &shellParseError{}
	}
	flushSegment()
	return segments, nil
}

func digitsOnly(text string) bool {
	if text == "" {
		return false
	}
	for _, r := range text {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

type shellParseError struct{}

func (*shellParseError) Error() string { return "unterminated shell quote or escape" }

type unsupportedShellError struct{}

func (*unsupportedShellError) Error() string { return "unsupported shell operator" }
