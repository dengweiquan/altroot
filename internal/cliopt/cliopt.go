// Package cliopt is the shared, pure scanner behind the HP-UX-style
// single-letter command lines of altrootdisk. It turns raw program
// arguments into a validated option list.
//
// Scanning follows the rules an hpux(1) / getopt(3) user expects:
//
//   - Every option is one rune introduced by '-'. Clusters such as
//     "-ms https://h" are read rune by rune.
//   - An option that takes one value must be last in its cluster. Each value takes a separate argument.
//   - An option that takes no value consumes nothing and scanning
//     continues inside the cluster ("-c -u" is "-c" then "-u").
//   - "--" ends option scanning; everything after it is an operand,
//     even a word that begins with '-'.
//   - Once an operand has been seen, later tokens are operands too;
//     "-x" after an operand is an error unless "--" separated them.
//     (This is the POSIX/Linux rule; it lets names that begin with
//     '-' be written after "--".)
//   - Long options are not part of this dialect. "--help" is the only
//     accepted long spelling, and only where the command's Spec
//     declares it.
//
// The scanner never touches the filesystem, the environment, the
// licence store or any other process state: callers may scan before
// asking for privileges. Interpreting values, checking combinations and
// deciding whether it is safe to run is the caller's job.

package cliopt

import (
	"fmt"
	"strings"
)

// Option is one option occurrence in order of appearance.
type Option struct {
	Rune   rune
	Values []string
}

// Result is a fully scanned command line.
type Result struct {
	Options  []Option
	Operands []string
}

// First returns the first occurrence of r.
func (r Result) First(r2 rune) (Option, bool) {
	for _, o := range r.Options {
		if o.Rune == r2 {
			return o, true
		}
	}
	return Option{}, false
}

// One returns the single value of the first occurrence of r.
func (r Result) One(r2 rune) (string, bool) {
	o, ok := r.First(r2)
	if !ok || len(o.Values) == 0 {
		return "", false
	}
	return o.Values[0], true
}

// All returns every value of every occurrence of r, in order.
func (r Result) All(r2 rune) []string {
	var out []string
	for _, o := range r.Options {
		if o.Rune == r2 {
			out = append(out, o.Values...)
		}
	}
	return out
}

// Has reports whether r occurred at least once.
func (r Result) Has(r2 rune) bool {
	_, ok := r.First(r2)
	return ok
}

// Count returns how many times r occurred.
func (r Result) Count(r2 rune) int {
	n := 0
	for _, o := range r.Options {
		if o.Rune == r2 {
			n++
		}
	}
	return n
}

// Spec declares one command's option letters.
type Spec struct {
	// Command is the program word used in messages, e.g. "altroot".
	Command string
	// Arity maps an option rune to how many values it takes. A rune
	// absent from the map takes none. Values above one are taken from
	// separate arguments only.
	Arity map[rune]int
	// Repeat lists options allowed more than once. Every other option
	// may appear at most once.
	Repeat map[rune]bool
	// ShortHelp adds "--help" as an accepted spelling of -h. Only
	// commands whose user interface is already migrated to long
	// spellings set it.
	ShortHelp bool
}

// Error is a scan failure, worded for the end user.
type Error struct {
	Command string
	Msg     string
}

func (e *Error) Error() string { return e.Command + ": " + e.Msg }

func (s Spec) errf(format string, args ...any) error {
	return &Error{Command: s.Command, Msg: fmt.Sprintf(format, args...)}
}

// Scan reads argv (the arguments after the program word).
func (s Spec) Scan(argv []string) (Result, error) {
	var res Result
	seen := map[rune]bool{}
	end := false
	operands := false
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if !end && a == "--" {
			end = true
			continue
		}
		if !end && strings.HasPrefix(a, "-") && a != "-" {
			if operands {
				return res, s.errf("未知选项 %s（用 -h 看帮助）：选项须写在参数之前，或用 -- 分隔", a)
			}
			if strings.HasPrefix(a, "--") {
				if s.ShortHelp && a == "--help" {
					if seen['h'] {
						return res, s.errf("选项 --help 重复")
					}
					seen['h'] = true
					res.Options = append(res.Options, Option{Rune: 'h'})
					continue
				}
				return res, s.errf("未知选项 %s（用 -h 看帮助）", a)
			}
			runes := []rune(a[1:])
			for j := 0; j < len(runes); j++ {
				r := runes[j]
				if _, ok := s.Arity[r]; !ok {
					return res, s.errf("未知选项 -%c（用 -h 看帮助）", r)
				}
				if seen[r] && !s.Repeat[r] {
					return res, s.errf("选项 -%c 重复", r)
				}
				seen[r] = true
				opt := Option{Rune: r}
				n := s.Arity[r]
				if n > 0 && j+1 != len(runes) {
					return res, s.errf("选项 -%c 必须位于组合末尾，取值须另写", r)
				}
				for k := 0; k < n; k++ {
					i++
					if i >= len(argv) || strings.HasPrefix(argv[i], "-") && argv[i] != "-" {
						return res, s.errf("选项 -%c 缺少取值", r)
					}
					opt.Values = append(opt.Values, argv[i])
				}
				res.Options = append(res.Options, opt)
			}
			continue
		}
		operands = true
		res.Operands = append(res.Operands, a)
	}
	return res, nil
}
