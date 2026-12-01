// Package grub parses grub.cfg menu entries.
package grub

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// unquoteTitle extracts the title from `menuentry 'TITLE' ...`.
func unquoteTitle(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "'") {
		return s
	}
	rest := s[1:]
	if i := strings.Index(rest, "'"); i >= 0 {
		return rest[:i]
	}
	return rest
}

// Titles returns menu titles in order. Entries inside a submenu are
// reported as "Parent>Child", which grub-set-default/grub-reboot accept.
// An indented menuentry line outside any submenu is a top-level
// entry, not a submenu child (UOS ESP full-config layout emits its
// 10_linux entries Tab-indented at top level); it is reported by
// bare title, or deactivate's PREV_DEFAULT (a bare title) can
// never round-trip through Titles.
func Titles(cfgPath string) []string {
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		return nil
	}
	var out []string
	var submenu string
	insub := false
	for _, line := range strings.Split(string(data), "\n") {
		switch {
		case strings.HasPrefix(line, "submenu '"):
			submenu = unquoteTitle(strings.TrimPrefix(line, "submenu "))
			insub = true
		case insub && line == "}":
			insub = false
			submenu = ""
		case strings.HasPrefix(line, "menuentry '"):
			out = append(out, unquoteTitle(strings.TrimPrefix(line, "menuentry ")))
		case !insub && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")):
			if trimmed := strings.TrimLeft(line, " \t"); strings.HasPrefix(trimmed, "menuentry '") {
				out = append(out, unquoteTitle(strings.TrimPrefix(trimmed, "menuentry ")))
			}
		case insub && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")):
			if i := strings.Index(line, "menuentry '"); i >= 0 {
				t := unquoteTitle(line[i+len("menuentry "):])
				out = append(out, submenu+">"+t)
			}
		}
	}
	return out
}

// MenuEntry is one parsed menuentry line with its access flags.
// GRUB password protection is per-entry: an entry boots without
// authentication only when its own line carries --unrestricted;
// an entry with --users boots only for those users (plus
// superusers); an entry with neither flag requires superuser
// authentication when protection is configured.
type MenuEntry struct {
	Title string
	// Unrestricted reports whether the line carries --unrestricted.
	Unrestricted bool
	// Users is the --users value ("" when the flag is absent).
	Users string
}

// ParseMenuEntries parses menuentry lines from grub.cfg text,
// mirroring Titles' submenu handling: submenu children are
// reported as "Parent>Child", and indented menuentry lines
// outside any submenu are top-level entries reported by bare
// title (see Titles).
func ParseMenuEntries(content string) []MenuEntry {
	var out []MenuEntry
	var submenu string
	insub := false
	for _, line := range strings.Split(content, "\n") {
		switch {
		case strings.HasPrefix(line, "submenu '"):
			submenu = unquoteTitle(strings.TrimPrefix(line, "submenu "))
			insub = true
		case insub && line == "}":
			insub = false
			submenu = ""
		case strings.HasPrefix(line, "menuentry '"):
			if e, ok := parseMenuEntryLine(line, ""); ok {
				out = append(out, e)
			}
		case !insub && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")):
			if trimmed := strings.TrimLeft(line, " \t"); strings.HasPrefix(trimmed, "menuentry '") {
				if e, ok := parseMenuEntryLine(trimmed, ""); ok {
					out = append(out, e)
				}
			}
		case insub && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")):
			if i := strings.Index(line, "menuentry '"); i >= 0 {
				if e, ok := parseMenuEntryLine(line[i:], submenu); ok {
					out = append(out, e)
				}
			}
		}
	}
	return out
}

// parseMenuEntryLine parses one `menuentry 'TITLE' [options] {`
// line; parent is the enclosing submenu title ("" at top level).
// It returns false when the line has no quoted title.
func parseMenuEntryLine(line, parent string) (MenuEntry, bool) {
	rest := strings.TrimSpace(strings.TrimPrefix(line, "menuentry "))
	if !strings.HasPrefix(rest, "'") {
		return MenuEntry{}, false
	}
	end := strings.Index(rest[1:], "'")
	if end < 0 {
		return MenuEntry{}, false
	}
	title := rest[1 : 1+end]
	if parent != "" {
		title = parent + ">" + title
	}
	e := MenuEntry{Title: title}
	fields := strings.Fields(rest[1+end+1:])
	for i := 0; i < len(fields); i++ {
		switch {
		case fields[i] == "--unrestricted":
			e.Unrestricted = true
		case fields[i] == "--users" && i+1 < len(fields):
			e.Users = fields[i+1]
			i++
		case strings.HasPrefix(fields[i], "--users="):
			e.Users = strings.TrimPrefix(fields[i], "--users=")
		}
	}
	return e, true
}

// PasswordProtected reports whether grub.cfg text configures
// GRUB password authentication: a superusers assignment (set or
// export) or a password line. Comment lines (#-prefixed) do not
// count — a commented-out password fragment is not protection.
func PasswordProtected(content string) bool {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") {
			continue
		}
		switch {
		case strings.HasPrefix(line, "set superusers="),
			line == "export superusers",
			strings.HasPrefix(line, "export superusers "),
			strings.HasPrefix(line, "password_pbkdf2 "),
			strings.HasPrefix(line, "password "):
			return true
		}
	}
	return false
}

// Entry is one GRUB-layer boot entry. Value is what grubenv's
// saved_entry / next_entry must hold to select it: the title for
// grub.cfg menuentries, the snippet ID for BLS entries (EL9+
// stores IDs there, not titles).
type Entry struct {
	Title string
	Value string
}

// Entries returns the grub.cfg entries followed by the BLS
// entries found next to the grub directory.
func Entries(cfgPath string) []Entry {
	var out []Entry
	for _, t := range Titles(cfgPath) {
		out = append(out, Entry{Title: t, Value: t})
	}
	seen := map[string]bool{}
	for _, e := range out {
		seen[e.Title] = true
	}
	for _, e := range blsEntries(cfgPath) {
		if !seen[e.Title] {
			seen[e.Title] = true
			out = append(out, e)
		}
	}
	return out
}

// BootTitles returns every title the GRUB layer can address: the
// grub.cfg menu entries plus, on BLS systems (RHEL 8+ and kin),
// the titles from /boot/loader/entries/*.conf. BLS entries never
// appear in grub.cfg, so a tool that validates targets against
// Titles alone cannot select the system's own entries there —
// altboot -p rejected exactly the title deactivate must restore
// (found on Rocky 8).
func BootTitles(cfgPath string) []string {
	var out []string
	for _, e := range Entries(cfgPath) {
		out = append(out, e.Title)
	}
	return out
}

// blsEntries reads the BLS snippets in loader/entries next to
// the grub directory: ID from the file name, title from the
// snippet's "title" line. When grub.cfg itself lives on the ESP
// (full-config ESP layouts with no /boot grub.cfg), the
// ESP-relative loader/entries does not exist, so /boot's
// loader/entries is scanned as well; Entries deduplicates by
// title, so scanning one directory twice is harmless.
func blsEntries(cfgPath string) []Entry {
	dirs := []string{filepath.Join(filepath.Dir(cfgPath), "..", "loader", "entries")}
	if filepath.Clean(dirs[0]) != "/boot/loader/entries" {
		dirs = append(dirs, "/boot/loader/entries")
	}
	var out []Entry
	for _, dir := range dirs {
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			if !strings.HasSuffix(e.Name(), ".conf") {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				continue
			}
			for _, line := range strings.Split(string(data), "\n") {
				if strings.HasPrefix(line, "title ") {
					id := strings.TrimSuffix(e.Name(), ".conf")
					out = append(out, Entry{Title: strings.TrimSpace(strings.TrimPrefix(line, "title ")), Value: id})
					break
				}
			}
		}
	}
	return out
}

// ResolveEntry maps an index, an exact title or ID, or a unique
// substring of either, to the entry.
func ResolveEntry(target string, entries []Entry) (Entry, error) {
	if n, err := strconv.Atoi(target); err == nil {
		if n >= 0 && n < len(entries) {
			return entries[n], nil
		}
		return Entry{}, fmt.Errorf("GRUB 菜单没有编号 %d 的项", n)
	}
	for _, e := range entries {
		if e.Title == target || e.Value == target {
			return e, nil
		}
	}
	var matches []Entry
	for _, e := range entries {
		if strings.Contains(e.Title, target) || strings.Contains(e.Value, target) {
			matches = append(matches, e)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	return Entry{}, fmt.Errorf("GRUB 菜单项 '%s' 匹配到 %d 个，请用完整标题", target, len(matches))
}

// Resolve maps an index ("0") or an exact/substring title to the exact title.
func Resolve(target string, titles []string) (string, error) {
	if n, err := strconv.Atoi(target); err == nil {
		if n >= 0 && n < len(titles) {
			return titles[n], nil
		}
		return "", fmt.Errorf("GRUB 菜单没有编号 %d 的项", n)
	}
	for _, t := range titles {
		if t == target {
			return t, nil
		}
	}
	var matches []string
	for _, t := range titles {
		if strings.Contains(t, target) {
			matches = append(matches, t)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	return "", fmt.Errorf("GRUB 菜单项 '%s' 匹配到 %d 个，请用完整标题", target, len(matches))
}
