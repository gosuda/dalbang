package approval

import (
	"path"
	"slices"
	"strings"
	"unicode"

	"gosuda.org/dalbang/internal/port"
)

// ShellAsksFirst reports whether command does what the shell's Ask-first
// patterns guard: it installs packages, deletes recursively by force, pushes
// with git, downloads something and runs a shell or interpreter, or names a
// path that one of Builtin's Ask-first rules guards for the file tools, such
// as ~/.ssh, since a command reads and writes what those tools do. A shell
// call that does is gated, so builtin-ask-gated raises a card for it. A
// false alarm costs one card; a miss leaves the call to Auto Review.
//
// shortcut: it reads the words of the command, not what bash runs, so eval,
// variables, globs, aliases and encoded text hide a command or a path from
// it. Auto Review still judges every shell call it lets through.
func ShellAsksFirst(command string) bool {
	line := unquote.Replace(strings.ReplaceAll(command, "\\\n", ""))

	return slices.ContainsFunc(guardedPaths, func(p string) bool { return namesPath(line, p) }) || runsGuarded(line)
}

// runsGuarded reports whether line, unquoted, runs a command the shell's
// Ask-first patterns guard.
func runsGuarded(line string) bool {
	segments := strings.FieldsFunc(line, func(r rune) bool { return strings.ContainsRune(separators, r) })

	var downloads, interprets bool

	for _, seg := range segments {
		words := strings.FieldsFunc(seg, func(r rune) bool { return unicode.IsSpace(r) || r == '<' || r == '>' })
		for i := range words {
			words[i] = path.Base(words[i])
		}

		if installs(words) || forceRemoves(words) || pushes(words) {
			return true
		}

		downloads = downloads || slices.ContainsFunc(words, func(w string) bool { return w == "curl" || w == "wget" })
		interprets = interprets || slices.ContainsFunc(words, interpreter)
	}

	return downloads && interprets
}

// guardedPaths are the paths under the desktop user's home, relative to it,
// that Builtin's Ask-first rules guard for files or write_file.
var guardedPaths = func() []string {
	var paths []string

	for _, r := range Builtin {
		under, ok := strings.CutPrefix(r.Scope.Target.Value, port.HomeDir+"/")
		if r.Kind == port.RuleAskFirst && r.Scope.Target.Kind == port.TargetPath && ok && !slices.Contains(paths, under) {
			paths = append(paths, under)
		}
	}

	return paths
}()

// namesPath reports whether line holds p as a whole path, as in ~/.ssh/id
// or $HOME/.bashrc, and not as part of a longer name, as in .ssh-backup or
// .bash_profile.
func namesPath(line, p string) bool {
	for at := 0; ; {
		i := strings.Index(line[at:], p)
		if i < 0 {
			return false
		}

		start, end := at+i, at+i+len(p)
		if (start == 0 || !nameByte(line[start-1])) && (end == len(line) || !nameByte(line[end])) {
			return true
		}

		at = start + 1
	}
}

// nameByte reports whether c can continue a file name next to a guarded
// path: a letter, a digit, '.', '-' or '_'.
func nameByte(c byte) bool {
	return c == '.' || c == '-' || c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// separators end one command of a line: lists, pipes, subshells, command
// substitutions and groups.
const separators = ";&|(){}\n\x60"

// unquote drops quoting, so "r"m and 'git' push read as the words bash runs.
// A backslash and newline, which continue a line, go before it, so the
// words they join stay one command.
var unquote = strings.NewReplacer("\"", "", "'", "", "\\", "")

// packageManagers are the commands that install packages with an install,
// i or add word; dpkg installs with -i.
var packageManagers = []string{
	"apt", "apt-get", "aptitude", "snap", "flatpak", "pip", "pip3", "pipx", "uv", "conda",
	"npm", "pnpm", "yarn", "bun", "cargo", "go", "gem", "brew",
}

var interpreters = []string{"sh", "bash", "dash", "zsh", "ksh", "fish", "python", "perl", "ruby", "node"}

// interpreter reports whether w names one of interpreters, with or without
// a version, as python3.12, perl5.36 and node22 do.
func interpreter(w string) bool {
	return slices.Contains(interpreters, strings.TrimRight(w, "0123456789."))
}

// valueFlags are the options of the package managers that take the next
// word as their value, as apt-get -o Dpkg::Options::=--force-confold and
// go -C dir do, so that word is not the verb.
var valueFlags = []string{"-o", "--option", "-c", "--config-file", "-t", "--target-release", "-C"}

func installs(words []string) bool {
	for i, w := range words {
		switch {
		case w == "dpkg" && slices.ContainsFunc(words[i+1:], func(a string) bool { return a == "-i" || a == "--install" }):
			return true
		case slices.Contains(packageManagers, w):
			if verb := firstOperand(words[i+1:]); verb == "install" || verb == "i" || verb == "add" {
				return true
			}
		}
	}

	return false
}

// forceRemoves reports an rm with both a recursive and a force flag, in any
// spelling: -rf, -fR, -r -f, --recursive --force.
func forceRemoves(words []string) bool {
	i := slices.Index(words, "rm")
	if i < 0 {
		return false
	}

	var flags strings.Builder

	for _, w := range words[i+1:] {
		switch {
		case w == "--recursive":
			flags.WriteString("r")
		case w == "--force":
			flags.WriteString("f")
		case strings.HasPrefix(w, "-") && !strings.HasPrefix(w, "--"):
			flags.WriteString(w)
		}
	}

	return strings.ContainsAny(flags.String(), "rR") && strings.ContainsRune(flags.String(), 'f')
}

func pushes(words []string) bool {
	i := slices.Index(words, "git")

	return i >= 0 && slices.Contains(words[i+1:], "push")
}

// firstOperand returns the first of words that is neither a flag nor the
// value of one of valueFlags.
func firstOperand(words []string) string {
	for i := 0; i < len(words); i++ {
		switch w := words[i]; {
		case slices.Contains(valueFlags, w):
			i++
		case !strings.HasPrefix(w, "-"):
			return w
		}
	}

	return ""
}
