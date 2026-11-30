package schemas

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// Schema patterns, written for JavaScript's RegExp with the u flag, compiled to
// mean the same in Go's RE2. Both read code points, so ^.$ takes an emoji in
// each, and RE2 already ends $ at the end of the text and keeps \d, \w and \b
// to ASCII. Without the rewrites, its \s misses Unicode spaces and U+000B, its
// . takes \r, U+2028 and U+2029, and it refuses \u, \c and [^]. What the u
// flag rejects, such as an escaped letter without a meaning or a lone brace,
// does not compile here either, so it fails every value as it does in
// JavaScript.

const (
	spaces    = `\t\n\x{0B}\f\r \x{A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}`
	notSpaces = `\x{0}-\x{8}\x{E}-\x{1F}\x{21}-\x{9F}\x{A1}-\x{167F}\x{1681}-\x{1FFF}\x{200B}-\x{2027}\x{202A}-\x{202E}\x{2030}-\x{205E}\x{2060}-\x{2FFF}\x{3001}-\x{FEFE}\x{FF00}-\x{10FFFF}`
	notDigits = `\x{0}-\x{2F}\x{3A}-\x{10FFFF}`
	notWord   = `\x{0}-\x{2F}\x{3A}-\x{40}\x{5B}-\x{5E}\x{60}\x{7B}-\x{10FFFF}`
)

// patternCacheLimit is how many patterns are kept, failures included. A pattern past it compiles each
// time it is used, so a datafile with endless patterns cannot grow the cache without end.
const patternCacheLimit = 4096

var (
	patternCacheMu sync.Mutex
	patternCache   = map[string]*regexp.Regexp{}
)

// compilePattern compiles a pattern, or gives nil when RE2 cannot compile it.
func compilePattern(source string) *regexp.Regexp {
	patternCacheMu.Lock()
	cached, found := patternCache[source]
	patternCacheMu.Unlock()
	if found {
		return cached
	}
	var regex *regexp.Regexp
	if translated, ok := translatePattern(source); ok {
		if compiled, err := regexp.Compile(translated); err == nil {
			regex = compiled
		}
	}
	patternCacheMu.Lock()
	if len(patternCache) < patternCacheLimit {
		patternCache[source] = regex
	}
	patternCacheMu.Unlock()
	return regex
}

func isHex(r rune) bool {
	return (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')
}

// syntaxCharacters are those the u flag lets an escape name as themselves, besides - in a class.
const syntaxCharacters = `^$\.*+?()[]{}|/`

// classAtom is what a class's last item is, which a dash can make the low end of a range.
type classAtom int

const (
	noAtom classAtom = iota
	characterAtom
	classEscapeAtom
)

// translatePattern writes JavaScript's pattern in RE2's syntax, or reports false
// for one the u flag rejects.
func translatePattern(source string) (string, bool) {
	runes := []rune(source)
	var out strings.Builder
	inClass := false
	lastAtom := noAtom
	rangePending := false
	at := func(index int) rune {
		if index < len(runes) {
			return runes[index]
		}
		return 0
	}
	// classItem notes an item of a class, refusing a range bounded by a class such as \d, as u does.
	classItem := func(atom classAtom) bool {
		if !inClass {
			return true
		}
		if rangePending {
			if atom == classEscapeAtom || lastAtom == classEscapeAtom {
				return false
			}
			lastAtom = noAtom
			rangePending = false
		} else {
			lastAtom = atom
		}
		return true
	}
	for index := 0; index < len(runes); index++ {
		current := runes[index]
		if current == '\\' {
			if index+1 >= len(runes) {
				return "", false
			}
			index++
			code := runes[index]
			atom := characterAtom
			if strings.ContainsRune("dDwWsS", code) {
				atom = classEscapeAtom
			}
			if !classItem(atom) {
				return "", false
			}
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
				if inClass {
					return "", false
				}
				out.WriteString(`\B`)
			case 'n', 'r', 't', 'f':
				out.WriteRune('\\')
				out.WriteRune(code)
			case 'u':
				if index+4 < len(runes) && isHex(at(index+1)) && isHex(at(index+2)) && isHex(at(index+3)) && isHex(at(index+4)) {
					// \uXXXX, which RE2 writes as \x{XXXX}.
					out.WriteString(`\x{` + string(runes[index+1:index+5]) + `}`)
					index += 4
				} else if at(index+1) == '{' {
					end := index + 2
					for end < len(runes) && isHex(runes[end]) {
						end++
					}
					if end == index+2 || end >= len(runes) || runes[end] != '}' {
						return "", false
					}
					out.WriteString(`\x{` + string(runes[index+2:end]) + `}`)
					index = end
				} else {
					return "", false
				}
			case 'x':
				if !isHex(at(index+1)) || !isHex(at(index+2)) {
					return "", false
				}
				out.WriteString(`\x{` + string(runes[index+1:index+3]) + `}`)
				index += 2
			case 'c':
				letter := at(index + 1)
				if !((letter >= 'a' && letter <= 'z') || (letter >= 'A' && letter <= 'Z')) {
					return "", false
				}
				out.WriteString(fmt.Sprintf(`\x{%X}`, letter%32))
				index++
			case '0':
				if next := at(index + 1); next >= '0' && next <= '9' {
					return "", false
				}
				out.WriteString(`\x{00}`)
			default:
				if code >= '1' && code <= '9' {
					// A back reference, which lint refuses in delivered schemas and RE2 cannot run.
					out.WriteRune('\\')
					out.WriteRune(code)
				} else if strings.ContainsRune(syntaxCharacters, code) || (inClass && code == '-') {
					out.WriteString(regexp.QuoteMeta(string(code)))
				} else {
					// The u flag rejects an escape without a meaning, such as \a or \- outside a class.
					return "", false
				}
			}
			continue
		}
		if inClass {
			if current == ']' {
				inClass = false
				out.WriteRune(']')
				continue
			}
			if current == '-' && lastAtom != noAtom && !rangePending && index+1 < len(runes) && runes[index+1] != ']' {
				rangePending = true
			} else if !classItem(characterAtom) {
				return "", false
			}
			if current == '[' {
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
			lastAtom = noAtom
			rangePending = false
			out.WriteRune('[')
			if at(index+1) == '^' {
				out.WriteRune('^')
				index++
			}
		case '.':
			out.WriteString(`[^\n\r\x{2028}\x{2029}]`)
		case '{':
			end := quantifierEnd(runes, index)
			if end == -1 {
				return "", false
			}
			out.WriteString(string(runes[index : end+1]))
			index = end
		case '}', ']':
			return "", false
		default:
			out.WriteRune(current)
		}
	}
	return out.String(), true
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
