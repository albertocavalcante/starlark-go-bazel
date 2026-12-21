package modulefile

import (
	"bytes"
	"fmt"
	"unicode/utf8"
)

// preflight checks source size and lexical structure before handing any source
// to the recursive Starlark parser. It intentionally bounds a superset of
// parser nesting and operators, including index/call chains and unary tokens.
// This is a resource guard; the parser itself diagnoses malformed syntax.
func (e *interpreter) preflight(src []byte) error {
	if err := e.ctx.Err(); err != nil {
		return err
	}
	if len(src) > e.limits.MaxBytes-e.inputBytes {
		return &LimitError{Resource: "input bytes", Limit: e.limits.MaxBytes}
	}
	if bytes.IndexByte(src, 0) >= 0 || !utf8.Valid(src) {
		return &UnsupportedError{Reason: "MODULE.bazel requires valid UTF-8 without NUL bytes"}
	}
	e.inputBytes += len(src)
	if err := e.charge((len(src) + 15) / 16); err != nil {
		return err
	}
	// Account conservatively for source/lexer and parser bookkeeping.
	if err := e.chargeMemory(len(src) * 8); err != nil {
		return err
	}
	return e.scanSource(src)
}

func (e *interpreter) scanSource(src []byte) error {
	depth, operators, statements, tokens := 0, 0, 0, 0
	statementStart := true
	for i := 0; i < len(src); {
		startsStatement := statementStart
		switch ch := src[i]; {
		case ch == ' ' || ch == '\t':
			i++
			continue
		case newline(ch) || ch == ';':
			if depth == 0 {
				operators = 0
				statementStart = true
			}
			i++
			continue
		case ch == '\\' && i+1 < len(src) && newline(src[i+1]):
			i += newlineWidth(src[i+1:]) + 1
			continue // explicit logical line continuation
		case ch == '#':
			for i < len(src) && !newline(src[i]) {
				i++
			}
			continue
		case ch == '\'' || ch == '"':
			i = skipQuoted(src, i)
			statementStart = false
		case ch == '(' || ch == '[' || ch == '{':
			depth++
			operators++
			i++
			statementStart = false
		case ch == ')' || ch == ']' || ch == '}':
			if depth > 0 {
				depth--
			}
			i++
			statementStart = false
		case identifierStart(ch):
			start := i
			i++
			for i < len(src) && identifierContinue(src[i]) {
				i++
			}
			if i-start > 256 {
				return &LimitError{Resource: "identifier bytes", Limit: 256}
			}
			word := string(src[start:i])
			if err := checkSourceWord(word, statementStart); err != nil {
				return err
			}
			if word == "and" || word == "or" || word == "not" || word == "if" || word == "else" || word == "for" || word == "in" {
				operators++
			}
			statementStart = false
		case digit(ch):
			start := i
			i++
			for i < len(src) && (identifierContinue(src[i]) || src[i] == '.') {
				i++
			}
			// The syntax parser builds arbitrary precision integer literals.
			// Cap their written length before parsing; evaluation checks the
			// precise bit length independently.
			if i-start > e.limits.MaxIntegerBits+16 {
				return &LimitError{Resource: "integer literal", Limit: e.limits.MaxIntegerBits}
			}
			statementStart = false
		default:
			if ch != ',' {
				operators++
			}
			i++
			statementStart = false
		}
		if startsStatement {
			statements++
			if err := e.checkItems(statements); err != nil {
				return err
			}
		}
		tokens++
		if tokens%128 == 0 {
			if err := e.ctx.Err(); err != nil {
				return err
			}
		}
		if depth > e.limits.MaxNesting {
			return &LimitError{Resource: "syntax nesting", Limit: e.limits.MaxNesting}
		}
		if operators > e.limits.MaxOperators {
			return &LimitError{Resource: "operators per statement", Limit: e.limits.MaxOperators}
		}
	}

	// Reserve parser node/token allocations even for inputs dominated by
	// many small literals or statements instead of long operator chains.
	if err := e.charge(tokens); err != nil {
		return err
	}
	return e.chargeMemory(tokens * 128)
}

func checkSourceWord(word string, statementStart bool) error {
	// Lambda can appear inside an expression; all other compound/control
	// statements must appear at statement start. Reject before parse to
	// prevent pathological recursive statement nesting.
	if word == "lambda" {
		return &UnsupportedError{Reason: "lambda expressions are not permitted in MODULE.bazel"}
	}
	if !statementStart {
		return nil
	}
	switch word {
	case "def", "for", "if", "elif", "else", "while", "load", "return", "break", "continue", "pass":
		return &UnsupportedError{Reason: fmt.Sprintf("%s statements are not permitted in MODULE.bazel", word)}
	}
	return nil
}

// skipQuoted skips one single-, double-, or triple-quoted string. Backslashes
// escape following quote bytes, including in raw string literals, so this
// handles quotes without counting embedded delimiter-looking content.
func skipQuoted(src []byte, start int) int {
	quote := src[start]
	width := 1
	if start+2 < len(src) && src[start+1] == quote && src[start+2] == quote {
		width = 3
	}
	for i := start + width; i < len(src); {
		if src[i] == '\\' {
			i += 2
			continue
		}
		if src[i] == quote {
			if width == 1 || i+2 < len(src) && src[i+1] == quote && src[i+2] == quote {
				return i + width
			}
		}
		i++
	}
	return len(src) // Let the parser report an unterminated literal.
}

func identifierStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func identifierContinue(c byte) bool {
	return identifierStart(c) || digit(c)
}

func digit(c byte) bool { return c >= '0' && c <= '9' }

func newline(c byte) bool { return c == '\n' || c == '\r' }

func newlineWidth(src []byte) int {
	if len(src) > 1 && src[0] == '\r' && src[1] == '\n' {
		return 2
	}
	return 1
}
