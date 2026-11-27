package schemas

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
	"unicode"
)

// Schema patterns, written for JavaScript's RegExp without flags, compiled to
// mean the same in Go's RE2. RE2 already ends $ at the end of the text and keeps
// \d, \w and \b to ASCII. Without the rewrites, its \s misses Unicode spaces and
// U+000B, its . takes \r, U+2028 and U+2029, and it refuses \u, \c and [^].
//
// One difference stays: JavaScript without flags reads a string in UTF-16
// units, so ^.$ refuses an emoji there and accepts it here.

const (
	spaces    = `\t\n\x{0B}\f\r \x{A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}`
	notSpaces = `\x{0}-\x{8}\x{E}-\x{1F}\x{21}-\x{9F}\x{A1}-\x{167F}\x{1681}-\x{1FFF}\x{200B}-\x{2027}\x{202A}-\x{202E}\x{2030}-\x{205E}\x{2060}-\x{2FFF}\x{3001}-\x{FEFE}\x{FF00}-\x{10FFFF}`
	notDigits = `\x{0}-\x{2F}\x{3A}-\x{10FFFF}`
	notWord   = `\x{0}-\x{2F}\x{3A}-\x{40}\x{5B}-\x{5E}\x{60}\x{7B}-\x{10FFFF}`
)

var patternCache sync.Map

type compiledPattern struct{ regex *regexp.Regexp }

// compilePattern compiles a pattern, or gives nil when RE2 cannot compile it.
func compilePattern(source string) *regexp.Regexp {
	if cached, found := patternCache.Load(source); found {
		return cached.(compiledPattern).regex
	}
	regex, err := regexp.Compile(translatePattern(source))
	if err != nil {
		regex = nil
	}
	patternCache.Store(source, compiledPattern{regex})
	return regex
}

func isHex(r rune) bool {
	return (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')
}

// translatePattern writes JavaScript's pattern in RE2's syntax.
func translatePattern(source string) string {
	runes := []rune(source)
	var out strings.Builder
	inClass := false
	at := func(index int) rune {
		if index < len(runes) {
			return runes[index]
		}
		return 0
	}
	for index := 0; index < len(runes); index++ {
		current := runes[index]
		if current == '\\' && index+1 < len(runes) {
			index++
			code := runes[index]
			switch code {
			case 'd':
				out.WriteString(pick(inClass, "0-9", "[0-9]"))
			case 'D':
				out.WriteString(pick(inClass, notDigits, "[^0-9]"))
			case 'w':
				out.WriteString(pick(inClass, "A-Za-z0-9_", "[A-Za-z0-9_]"))
			case 'W':
				out.WriteString(pick(inClass, notWord, "[^A-Za-z0-9_]"))
			case 's':
				out.WriteString(pick(inClass, spaces, "["+spaces+"]"))
			case 'S':
				out.WriteString(pick(inClass, notSpaces, "[^"+spaces+"]"))
			case 'v':
				out.WriteString(`\x{0B}`)
			case 'b':
				out.WriteString(pick(inClass, `\x{08}`, `\b`))
			case 'B':
				out.WriteString(pick(inClass, "B", `\B`))
			case 'n', 'r', 't', 'f':
				out.WriteRune('\\')
				out.WriteRune(code)
			case 'u':
				// \uXXXX is a UTF-16 unit, which RE2 writes as \x{XXXX}.
				if index+4 < len(runes) && isHex(at(index+1)) && isHex(at(index+2)) && isHex(at(index+3)) && isHex(at(index+4)) {
					out.WriteString(`\x{` + string(runes[index+1:index+5]) + `}`)
					index += 4
				} else {
					out.WriteRune('u')
				}
			case 'x':
				if isHex(at(index+1)) && isHex(at(index+2)) {
					out.WriteString(`\x{` + string(runes[index+1:index+3]) + `}`)
					index += 2
				} else {
					out.WriteRune('x')
				}
			case 'c':
				if letter := at(index + 1); (letter >= 'a' && letter <= 'z') || (letter >= 'A' && letter <= 'Z') {
					out.WriteString(fmt.Sprintf(`\x{%X}`, letter%32))
					index++
				} else {
					out.WriteString(`\\c`)
				}
			case '0':
				out.WriteString(`\x{00}`)
			default:
				if unicode.IsDigit(code) {
					// A back reference, which lint refuses in delivered schemas and RE2 cannot run.
					out.WriteRune('\\')
					out.WriteRune(code)
				} else if unicode.IsLetter(code) {
					// Without flags JavaScript reads an unknown escape, such as \p, as the letter.
					out.WriteRune(code)
				} else {
					out.WriteString(regexp.QuoteMeta(string(code)))
				}
			}
			continue
		}
		if inClass {
			if current == ']' {
				inClass = false
				out.WriteRune(']')
			} else if current == '[' {
				// RE2 reads [: as a POSIX class, where JavaScript reads the characters.
				out.WriteString(`\[`)
			} else {
				out.WriteRune(current)
			}
			continue
		}
		switch current {
		case '[':
			if at(index+1) == '^' && at(index+2) == ']' {
				// Any character, as JavaScript reads an empty negated class.
				out.WriteString(`[\x{0}-\x{10FFFF}]`)
				index += 2
				continue
			}
			if at(index+1) == ']' {
				// Nothing, as JavaScript reads an empty class.
				out.WriteString(`[^\x{0}-\x{10FFFF}]`)
				index++
				continue
			}
			inClass = true
			out.WriteRune('[')
			if at(index+1) == '^' {
				out.WriteRune('^')
				index++
			}
		case '.':
			out.WriteString(`[^\n\r\x{2028}\x{2029}]`)
		case '{':
			if end := quantifierEnd(runes, index); end != -1 {
				out.WriteString(string(runes[index : end+1]))
				index = end
			} else {
				out.WriteString(`\{`)
			}
		case '}':
			out.WriteString(`\}`)
		default:
			out.WriteRune(current)
		}
	}
	return out.String()
}

func pick(inClass bool, inside string, outside string) string {
	if inClass {
		return inside
	}
	return outside
}

// quantifierEnd gives where a { that starts {n}, {n,} or {n,m} ends, which JavaScript reads as a quantifier, or -1.
func quantifierEnd(runes []rune, start int) int {
	index := start + 1
	digits := 0
	for index < len(runes) && runes[index] >= '0' && runes[index] <= '9' {
		index++
		digits++
	}
	if digits == 0 || index >= len(runes) {
		return -1
	}
	if runes[index] == '}' {
		return index
	}
	if runes[index] != ',' {
		return -1
	}
	index++
	for index < len(runes) && runes[index] >= '0' && runes[index] <= '9' {
		index++
	}
	if index < len(runes) && runes[index] == '}' {
		return index
	}
	return -1
}
