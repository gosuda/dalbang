package approval

import (
	"path"
	"slices"
	"strings"
)

// ShellAsksFirst reports whether command does what the shell's Ask-first
// patterns guard: it installs packages, deletes recursively by force, pushes
// with git, or downloads something and runs a shell or interpreter. A shell
// call that does is gated, so builtin-ask-gated raises a card for it. A
// false alarm costs one card; a miss leaves the call to Auto Review.
//
// shortcut: it reads the words of the command, not what bash runs, so eval,
// variables, aliases and encoded text hide a command from it. Auto Review
// still judges every shell call it lets through.
func ShellAsksFirst(command string) bool {
	segments := strings.FieldsFunc(unquote.Replace(command), func(r rune) bool { return strings.ContainsRune(separators, r) })

	var downloads, interprets bool

	for _, seg := range segments {
		words := strings.Fields(seg)
		for i := range words {
			words[i] = path.Base(words[i])
		}

		if installs(words) || forceRemoves(words) || pushes(words) {
			return true
		}

		downloads = downloads || slices.ContainsFunc(words, func(w string) bool { return w == "curl" || w == "wget" })
		interprets = interprets || slices.ContainsFunc(words, func(w string) bool { return slices.Contains(interpreters, w) })
	}

	return downloads && interprets
}

// separators end one command of a line: lists, pipes, subshells, command
// substitutions and groups.
const separators = ";&|(){}\n\x60"

// unquote drops quoting, so "r"m and 'git' push read as the words bash runs.
var unquote = strings.NewReplacer("\"", "", "'", "", "\\", "")

// packageManagers are the commands that install packages with an install,
// i or add word; dpkg installs with -i.
var packageManagers = []string{
	"apt", "apt-get", "aptitude", "snap", "flatpak", "pip", "pip3", "pipx", "uv", "conda",
	"npm", "pnpm", "yarn", "bun", "cargo", "go", "gem", "brew",
}

var interpreters = []string{"sh", "bash", "dash", "zsh", "ksh", "fish", "python", "python3", "perl", "ruby", "node"}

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

// firstOperand returns the first of words that is not a flag.
func firstOperand(words []string) string {
	for _, w := range words {
		if !strings.HasPrefix(w, "-") {
			return w
		}
	}

	return ""
}
