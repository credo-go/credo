package sqldb

import "strings"

// withoutLiterals returns text with a question mark for each string and each
// number and without its block comments. It is false for a text whose
// literals it cannot find for certain: it then gives up rather than let a
// value through. It is no parser: what it does not know, such as an escape
// inside a string, ends it.
func withoutLiterals(family driverFamily, text string) (string, bool) {
	switch family {
	case driverFamilyPostgres, driverFamilyMySQL, driverFamilySQLite:
	default:
		return "", false
	}
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); {
		c := text[i]
		next := byte(0)
		if i+1 < len(text) {
			next = text[i+1]
		}
		switch {
		case c == '\'' || c == '"' && family == driverFamilyMySQL:
			end := quotedEnd(text, i)
			if end < 0 || strings.IndexByte(text[i:end], '\\') >= 0 {
				return "", false
			}
			b.WriteByte('?')
			i = end
		case c == '"' || c == '`':
			end := quotedEnd(text, i)
			if end < 0 {
				return "", false
			}
			b.WriteString(text[i:end])
			i = end
		case c == '/' && next == '*':
			n := strings.Index(text[i+2:], "*/")
			if n < 0 || strings.Contains(text[i+2:i+2+n], "/*") {
				return "", false // unclosed, or nested as PostgreSQL allows
			}
			i += n + 4
		case c == '-' && next == '-',
			c == '#' && family == driverFamilyMySQL,
			c == '[' && family == driverFamilySQLite,
			c == '\\', c == 0:
			return "", false
		case c == '$' && family == driverFamilyPostgres:
			if !isDigit(next) {
				return "", false // a dollar-quoted string
			}
			end := i + 1
			for end < len(text) && isDigit(text[end]) {
				end++
			}
			b.WriteString(text[i:end])
			i = end
		case isDigit(c):
			b.WriteByte('?')
			i = numberEnd(text, i)
		case isWord(c):
			end := i
			for end < len(text) && isWord(text[end]) {
				end++
			}
			b.WriteString(text[i:end])
			i = end
		default:
			b.WriteByte(c)
			i++
		}
	}
	return strings.TrimSpace(b.String()), true
}

// quotedEnd returns the index after the quote that closes the one at i, which
// a doubled quote does not, or -1.
func quotedEnd(text string, i int) int {
	quote := text[i]
	for j := i + 1; j < len(text); j++ {
		if text[j] != quote {
			continue
		}
		if j+1 < len(text) && text[j+1] == quote {
			j++
			continue
		}
		return j + 1
	}
	return -1
}

// numberEnd returns the index after the number at i, an exponent's sign and a
// hexadecimal number's letters included.
func numberEnd(text string, i int) int {
	j := i
	for j < len(text) {
		c := text[j]
		signed := (c == '+' || c == '-') && j > i && (text[j-1] == 'e' || text[j-1] == 'E')
		if !isWord(c) && c != '.' && !signed {
			break
		}
		j++
	}
	return j
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }

// isWord reports whether c continues an identifier or a keyword. Every byte
// of a multibyte character does.
func isWord(c byte) bool {
	return isLetter(c) || isDigit(c) || c == '_' || c == '$' || c >= 0x80
}
