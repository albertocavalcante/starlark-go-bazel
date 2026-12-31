package modulefile

import (
	"bytes"
	"strings"
	"unicode/utf8"
)

// Bazel strings hold bytes, so "\303\251" is the same string as "é". The Go
// scanner refuses octal escapes above \177. Each one is replaced before the parse
// by a private-use character, and put back in the values of the literals. Padding
// keeps the four columns of the escape, so positions stay right.
const (
	octalBase = 0x10FE00
	octalLow  = octalBase + 0x80
	octalHigh = octalBase + 0xFF
	octalPad  = "000"
)

// hideOctalEscapes reports whether it replaced any escape.
func hideOctalEscapes(src []byte) (out []byte, hidden bool, err error) {
	if !bytes.Contains(src, []byte(`\2`)) && !bytes.Contains(src, []byte(`\3`)) {
		return src, false, nil
	}
	copied := 0
	for i := 0; i < len(src); {
		switch ch := src[i]; {
		case ch == '#':
			for i < len(src) && !newline(src[i]) {
				i++
			}
		case identifierStart(ch):
			start := i
			for i < len(src) && identifierContinue(src[i]) {
				i++
			}
			// A raw string has no escapes.
			if string(src[start:i]) == "r" && i < len(src) && (src[i] == '"' || src[i] == '\'') {
				i = skipQuoted(src, i)
			}
		case ch == '"' || ch == '\'':
			end := skipQuoted(src, i)
			for i < end {
				if src[i] != '\\' {
					i++
					continue
				}
				if b, ok := highOctal(src[i+1 : end]); ok {
					out = append(out, src[copied:i]...)
					out = append(utf8.AppendRune(out, octalBase+rune(b)), octalPad...)
					i += 4
					copied = i
					continue
				}
				i += 2
			}
			i = end
		default:
			i++
		}
	}
	if copied == 0 {
		return src, false, nil
	}
	if bytes.ContainsFunc(src, isHiddenOctal) {
		return nil, false, &UnsupportedError{Reason: "octal escapes together with private-use characters are not supported"}
	}
	return append(out, src[copied:]...), true, nil
}

// highOctal reads the digits of an escape from \200 to \377.
func highOctal(digits []byte) (byte, bool) {
	if len(digits) < 3 || digits[0] != '2' && digits[0] != '3' {
		return 0, false
	}
	value := byte(0)
	for _, d := range digits[:3] {
		if d < '0' || d > '7' {
			return 0, false
		}
		value = value<<3 | (d - '0')
	}
	return value, true
}

func isHiddenOctal(r rune) bool { return r >= octalLow && r <= octalHigh }

// showOctalEscapes puts the hidden bytes back in the value of a literal.
func showOctalEscapes(s string) (string, error) {
	var out strings.Builder
	for i, skip := 0, 0; i < len(s); i += skip {
		r, width := utf8.DecodeRuneInString(s[i:])
		skip = width
		if isHiddenOctal(r) {
			skip += len(octalPad)
			out.WriteByte(byte(r - octalBase)) //nolint:gosec // isHiddenOctal keeps it below 256
		} else {
			out.WriteString(s[i : i+width])
		}
	}
	if !utf8.ValidString(out.String()) {
		return "", &UnsupportedError{Reason: "octal escapes must form valid UTF-8"}
	}
	return out.String(), nil
}
