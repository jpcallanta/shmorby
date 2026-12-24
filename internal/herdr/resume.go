package herdr

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode"
)

// Returns the executable's plain command name when it resolves to itself on
// PATH.
func CommandName() string {
	if len(os.Args) == 0 {
		return ""
	}
	name := filepath.Base(os.Args[0])
	if name == "" || strings.ContainsAny(name, `/\\`) {
		return ""
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return ""
	}
	executable, err := os.Executable()
	if err != nil {
		return ""
	}
	pathInfo, err := os.Stat(path)
	if err != nil {
		return ""
	}
	executableInfo, err := os.Stat(executable)
	if err != nil || !os.SameFile(pathInfo, executableInfo) {
		return ""
	}

	return name
}

// Returns the argv that reopens the configured session.
func ResumeArgv(opts Options) []string {
	if !opts.Resumable || opts.SessionID == "" || opts.Command == "" {
		return nil
	}
	argv := []string{opts.Command, "--session", opts.SessionID}
	for _, flag := range []struct {
		name  string
		value string
	}{
		{name: "--config", value: opts.ConfigFile},
		{name: "--scope-file", value: opts.ScopeFile},
		{name: "--system-prompt-file", value: opts.SystemPrompt},
	} {
		if flag.value != "" {
			argv = append(argv, flag.name, flag.value)
		}
	}
	if opts.NoTUI {
		argv = append(argv, "--no-tui")
	}

	return argv
}

// Returns an error when argv cannot be accepted by Herdr.
func ValidateResume(argv []string) error {
	if len(argv) == 0 {
		return fmt.Errorf("resume command is empty")
	}
	if strings.ContainsAny(argv[0], `/\\`) || argv[0] == "" {
		return fmt.Errorf("resume command must start with a command name")
	}
	if len(argv) > 64 {
		return fmt.Errorf("resume command has more than 64 arguments")
	}

	total := 0
	for _, arg := range argv {
		total += len(arg) + 1
		if strings.ContainsRune(arg, '\'') {
			return fmt.Errorf("resume argument contains an apostrophe")
		}
		for _, r := range arg {
			if unicode.IsControl(r) {
				return fmt.Errorf("resume argument contains a control character")
			}
		}
	}
	if total > 8*1024 {
		return fmt.Errorf("resume command exceeds 8 KiB")
	}

	return nil
}

// Returns a printable, single-line message limited to 80 runes.
func sanitizeMessage(message string) string {
	var cleaned strings.Builder
	for _, r := range message {
		if unicode.IsControl(r) {
			if unicode.IsSpace(r) {
				cleaned.WriteByte(' ')
			}
			continue
		}
		cleaned.WriteRune(r)
	}
	message = strings.Join(strings.Fields(cleaned.String()), " ")
	runes := []rune(message)
	if len(runes) > 80 {
		message = string(runes[:80])
	}

	return message
}
