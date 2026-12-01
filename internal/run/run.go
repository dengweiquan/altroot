// Package run provides helpers for executing external commands,
// logging, root checks and interactive confirmation.
package run

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

var logPath string

// InitLog sets the log file path; empty disables file logging.
func InitLog(path string) { logPath = path }

func writeLog(line string) {
	if logPath == "" {
		return
	}
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "[%s] %s\n", time.Now().Format("2006-01-02 15:04:05"), line)
}

// Info prints to stdout and logs the message.
func Info(format string, args ...any) {
	s := fmt.Sprintf(Tr(format), args...)
	fmt.Println(s)
	writeLog("INFO: " + s)
}

// Die prints an error to stderr, logs it, and exits with status 1.
func Die(format string, args ...any) {
	s := fmt.Sprintf(Tr(format), args...)
	prefix := "错误: "
	if English {
		prefix = "Error: "
	}
	fmt.Fprintln(os.Stderr, prefix+s)
	writeLog("ERROR: " + s)
	os.Exit(1)
}

// Warn prints a warning to stdout and logs it.
func Warn(format string, args ...any) {
	s := fmt.Sprintf(Tr(format), args...)
	prefix := "警告: "
	if English {
		prefix = "Warning: "
	}
	fmt.Println(prefix + s)
	writeLog("WARN: " + s)
}

// Out runs a command and returns its trimmed stdout. On failure the
// command's stderr is appended to the error: silently swallowing it
// once turned a plain "lsblk: unknown column" into an undebuggable
// "exit status 1".
func Out(name string, args ...string) (string, error) {
	c := exec.Command(name, args...)
	var stderr bytes.Buffer
	c.Stderr = &stderr
	b, err := c.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, msg)
		}
		return "", fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(b)), nil
}

// Live runs a command with stdio connected to the terminal.
func Live(name string, args ...string) error {
	c := exec.Command(name, args...)
	c.Stdin = os.Stdin
	c.Stdout = os.Stdout
	c.Stderr = os.Stderr
	if err := c.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}

// NeedRoot exits if the effective UID is not 0.
func NeedRoot() {
	if os.Geteuid() != 0 {
		Die("需要 root 权限")
	}
}

// IsEFI reports whether the system was booted via UEFI firmware
// (/sys/firmware/efi exists only on an EFI boot).
func IsEFI() bool {
	st, err := os.Stat("/sys/firmware/efi")
	return err == nil && st.IsDir()
}

// stdinReader is shared by Confirm and PromptLine: creating a fresh
// bufio.Reader per prompt would let the first reader buffer (and
// discard) input meant for later prompts when stdin is a pipe.
var stdinReader *bufio.Reader

// readLine reads one line from stdin; ok is false on EOF with no input.
func readLine() (string, bool) {
	if stdinReader == nil {
		stdinReader = bufio.NewReader(os.Stdin)
	}
	line, err := stdinReader.ReadString('\n')
	line = strings.TrimSpace(line)
	if line == "" && err != nil {
		return "", false
	}
	return line, true
}

// Confirm prompts "[y/N]"; the yesEnv environment variable set to "1"
// skips the prompt (non-interactive mode).
func Confirm(yesEnv, prompt string) bool {
	if os.Getenv(yesEnv) == "1" {
		return true
	}
	fmt.Printf("%s [y/N] ", Tr(prompt))
	line, _ := readLine()
	return strings.ToLower(line) == "y"
}

// PromptLine prints a prompt and returns the line the user typed
// (trimmed). ok is false when stdin hit EOF with no input at all.
func PromptLine(prompt string) (string, bool) {
	fmt.Print(Tr(prompt))
	return readLine()
}

// Interactive reports whether prompts would actually be shown, i.e.
// the yesEnv variable is not set to "1".
func Interactive(yesEnv string) bool { return os.Getenv(yesEnv) != "1" }
