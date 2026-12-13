package telemetry

import "strings"

// maxNameLen bounds a rollup's name (a route or a query fingerprint).
const maxNameLen = 300

// Fingerprint turns an SQL statement into its shape, so that the same
// query with different values is counted together: string and number
// literals become ?, a list of them becomes one ?, repeated VALUES tuples
// become one, and whitespace is collapsed. Placeholders ($1, :name, ?) and
// identifiers (including quoted ones) are kept, numbered ones (?1) too.
func Fingerprint(q string) string {
	var b strings.Builder
	space := false
	for i := 0; i < len(q); {
		c := q[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			space = true
			i++
			continue
		case c == '-' && i+1 < len(q) && q[i+1] == '-': // comment to the end of the line
			for i < len(q) && q[i] != '\n' {
				i++
			}
			space = true
			continue
		case c == '/' && i+1 < len(q) && q[i+1] == '*':
			end := strings.Index(q[i+2:], "*/")
			if end < 0 {
				i = len(q)
			} else {
				i += end + 4
			}
			space = true
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		switch {
		case c == '\'': // a string literal; '' escapes a quote
			i++
			for i < len(q) {
				if q[i] == '\'' {
					if i+1 < len(q) && q[i+1] == '\'' {
						i += 2
						continue
					}
					break
				}
				i++
			}
			i++
			b.WriteByte('?')
		case c == '"' || c == '`': // a quoted identifier, kept
			end := strings.IndexByte(q[i+1:], c)
			if end < 0 {
				end = len(q) - i - 1
			}
			b.WriteString(q[i:min(len(q), i+end+2)])
			i += end + 2
		case isDigit(c) || (c == '.' && i+1 < len(q) && isDigit(q[i+1])):
			prev := byte(0)
			if b.Len() > 0 {
				prev = b.String()[b.Len()-1]
			}
			start := i
			for i < len(q) && (isWord(q[i]) || q[i] == '.') {
				i++
			}
			if isWord(prev) || prev == '$' || prev == ':' || prev == '@' || prev == '?' { // part of a name or a placeholder
				b.WriteString(q[start:i])
			} else {
				b.WriteByte('?')
			}
		default:
			b.WriteByte(c)
			i++
		}
	}
	return truncate(collapseLists(b.String()), maxNameLen)
}

// collapseLists turns (?, ?, ?) into (?) and VALUES (?), (?) into VALUES (?).
func collapseLists(s string) string {
	for _, r := range [][2]string{{"?, ?", "?"}, {"?,?", "?"}, {"(?), (?)", "(?)"}, {"(?),(?)", "(?)"}} {
		for strings.Contains(s, r[0]) {
			s = strings.ReplaceAll(s, r[0], r[1])
		}
	}
	return s
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isWord(c byte) bool {
	return c == '_' || isDigit(c) || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// truncate cuts s to at most n bytes without splitting a UTF-8 character.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n] + "…"
}
