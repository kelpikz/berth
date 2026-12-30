package envfile

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// check refuses text that Compose cannot read, and changes to settings that
// control Compose or Docker. Such a change can point Berth at other containers.
func check(old, text string) error {
	settings, err := parse(text)
	if err != nil {
		return err
	}
	oldSettings, _ := parse(old) // The user can be here to repair this file.
	for _, pair := range [][2]map[string]string{{settings, oldSettings}, {oldSettings, settings}} {
		for name, value := range pair[0] {
			if other, ok := pair[1][name]; !ok || other != value {
				return fmt.Errorf("Berth cannot add, change or remove %s, because it controls Docker itself. Edit it on the server", name)
			}
		}
	}
	return nil
}

// parse finds the first line that Compose cannot read, and the settings that
// control Compose or Docker. It follows the rules of the Compose .env parser.
// Errors contain no text from the file, because a bad line can be a secret.
func parse(text string) (map[string]string, error) {
	settings := map[string]string{}
	var firstErr error
	rest := strings.TrimPrefix(text, "\ufeff")
	for {
		rest = strings.TrimLeftFunc(rest, unicode.IsSpace)
		if rest == "" {
			return settings, firstErr
		}
		start := rest
		if rest[0] == '#' {
			_, rest, _ = strings.Cut(rest, "\n")
			continue
		}

		name, value, next, problem := statement(rest)
		if problem != "" {
			if firstErr == nil {
				line := 1 + strings.Count(text[:len(text)-len(start)], "\n")
				firstErr = fmt.Errorf("line %d: %s", line, problem)
			}
			_, rest, _ = strings.Cut(start, "\n")
			continue
		}
		if strings.HasPrefix(name, "COMPOSE_") || strings.HasPrefix(name, "DOCKER_") {
			settings[name] += strconv.Quote(value) // A name can be in the file more than once.
		}
		rest = next
	}
}

// isSpace reports the spaces that Compose skips in a line. A quote after any
// other Unicode space does not start a quoted value.
func isSpace(r rune) bool {
	return strings.ContainsRune("\t\v\f\r \u0085\u00a0", r)
}

// statement splits "NAME=value" from the start of text.
func statement(text string) (name, value, rest string, problem string) {
	if after, ok := strings.CutPrefix(text, "export"); ok && after != "" && strings.ContainsAny(after[:1], "\t\n\f\r ") {
		text = strings.TrimLeftFunc(after, isSpace)
	}
	end := strings.IndexAny(text, "=:\n")
	if end < 0 {
		end = len(text)
	}
	name = strings.TrimFunc(text[:end], isSpace)
	if name == "" {
		return "", "", "", "the name is missing"
	}
	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) && !strings.ContainsRune("_.-[]", r) {
			return "", "", "", "a name can contain only letters, numbers and _ . -"
		}
	}
	if end == len(text) || text[end] == '\n' {
		return name, "\n", text[end:], "" // Only a name: Compose uses the server's value. No real value is "\n".
	}

	text = strings.TrimLeftFunc(text[end+1:], isSpace)
	if text == "" || (text[0] != '"' && text[0] != '\'') {
		value, rest, _ = strings.Cut(text, "\n")
		value, _, _ = strings.Cut(value, " #")
		return name, strings.TrimSpace(value), rest, ""
	}
	for i := 1; i < len(text); i++ {
		switch text[i] {
		case '\\':
			i++
		case text[0]:
			return name, text[:i+1], text[i+1:], ""
		}
	}
	return "", "", "", "the closing quote is missing"
}
