package modulefile

import (
	"fmt"
	"math/bits"
	"strings"
	"unicode/utf8"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

// The operations in this file are deliberately allowlisted. Starlark values
// supplied by the evaluator are not a license to run their underlying Go
// methods, most of which are not interruptible. In particular, check sizes
// before calling anything that can expand a string or collection.
func (e *interpreter) unary(op syntax.Token, v starlark.Value) (starlark.Value, error) {
	if err := e.chargeValue(v); err != nil {
		return nil, err
	}
	switch v.(type) {
	case starlark.Int, starlark.Float, starlark.Bool, starlark.NoneType, starlark.String, starlark.Tuple, *starlark.List, *starlark.Dict:
	default:
		return nil, &UnsupportedError{Reason: "unary operation on " + v.Type()}
	}
	if n, ok := v.(starlark.Int); ok && op == syntax.TILDE && n.BigInt().BitLen() >= e.limits.MaxIntegerBits {
		return nil, &LimitError{Resource: "integer bits", Limit: e.limits.MaxIntegerBits}
	}
	result, err := starlark.Unary(op, v)
	return e.checkedResult(result, err)
}

func (e *interpreter) checkedResult(result starlark.Value, err error) (starlark.Value, error) {
	if err != nil {
		return nil, err
	}
	if err := e.chargeValue(result); err != nil {
		return nil, err
	}
	return result, nil
}

func (e *interpreter) binary(op syntax.Token, left, right starlark.Value) (starlark.Value, error) {
	before := e.work
	if err := e.chargeValue(left); err != nil {
		return nil, err
	}
	leftCost := e.work - before
	before = e.work
	if err := e.chargeValue(right); err != nil {
		return nil, err
	}
	rightCost := e.work - before
	if !operationValue(left) || !operationValue(right) {
		return nil, &UnsupportedError{Reason: "binary operation on opaque or callable value"}
	}
	switch op {
	case syntax.EQL, syntax.NEQ, syntax.LT, syntax.LE, syntax.GT, syntax.GE:
		if collectionValue(left) && collectionValue(right) {
			if err := e.chargeProduct(leftCost, rightCost); err != nil {
				return nil, err
			}
		}
		result, err := starlark.Compare(op, left, right)
		return starlark.Bool(result), err
	case syntax.IN, syntax.NOT_IN:
		if err := e.membershipCost(left, right); err != nil {
			return nil, err
		}
	case syntax.PLUS:
		if err := e.checkAddition(left, right); err != nil {
			return nil, err
		}
	case syntax.STAR:
		if err := e.checkMultiplication(left, right); err != nil {
			return nil, err
		}
	case syntax.LTLT, syntax.GTGT:
		if err := e.checkShift(op, left, right); err != nil {
			return nil, err
		}
		if x, ok := left.(starlark.Int); ok {
			// Native Binary hard-codes a 512-bit shift count. Our
			// preflight instead enforces the configured integer ceiling.
			n, _ := starlark.AsInt32(right)
			if op == syntax.LTLT {
				return e.checkedResult(x.Lsh(uint(n)), nil)
			}
			return e.checkedResult(x.Rsh(uint(n)), nil)
		}
	case syntax.PIPE:
		if err := e.checkDictUnion(left, right); err != nil {
			return nil, err
		}
	case syntax.PERCENT:
		if format, ok := left.(starlark.String); ok {
			if err := e.checkInterpolation(string(format), right); err != nil {
				return nil, err
			}
		}
	}
	result, err := starlark.Binary(op, left, right)
	return e.checkedResult(result, err)
}

func operationValue(v starlark.Value) bool {
	switch v.(type) {
	case starlark.NoneType, starlark.Bool, starlark.Int, starlark.Float, starlark.String, *starlark.List, starlark.Tuple, *starlark.Dict:
		return true
	default:
		return v.Type() == "range"
	}
}

func collectionValue(v starlark.Value) bool {
	switch v.(type) {
	case starlark.Tuple, *starlark.List, *starlark.Dict:
		return true
	default:
		return false
	}
}

func (e *interpreter) membershipCost(needle, haystack starlark.Value) error {
	if d, ok := haystack.(*starlark.Dict); ok {
		return e.chargeHash(needle, d.Len()+1)
	}
	if s, ok := haystack.(starlark.String); ok {
		if key, ok := needle.(starlark.String); ok {
			return e.chargeSearch(string(s), string(key))
		}
	}
	if collectionValue(haystack) {
		before := e.work
		if err := e.chargeValue(needle); err != nil {
			return err
		}
		needleCost := e.work - before
		before = e.work
		if err := e.chargeValue(haystack); err != nil {
			return err
		}
		return e.chargeProduct(needleCost, e.work-before)
	}
	return nil
}

// chargeRepeatedValue bounds scans, repetitions and formatting that can
// revisit the same shared substructure many times.
func (e *interpreter) chargeRepeatedValue(v starlark.Value, n int) error {
	for range n {
		if err := e.chargeValue(v); err != nil {
			return err
		}
	}
	return nil
}

func (e *interpreter) reserveExpansion(unit, count, limit int, resource string) error {
	if unit < 0 || count < 0 || count > 0 && unit > limit/count {
		return &LimitError{Resource: resource, Limit: limit}
	}
	size := unit * count
	if size > limit {
		return &LimitError{Resource: resource, Limit: limit}
	}
	if err := e.charge(size); err != nil {
		return err
	}
	return e.chargeMemory(size)
}

const valueBytesResource = "value bytes"

func (e *interpreter) reserveString(n int) error {
	return e.reserveExpansion(n, 1, e.limits.MaxValueBytes, valueBytesResource)
}

func (e *interpreter) reserveItems(n int) error {
	if n < 0 || n > e.limits.MaxItems {
		return &LimitError{Resource: collectionItemsResource, Limit: e.limits.MaxItems}
	}
	// Reserve container entries before creating the list/tuple. This is
	// conservative for the pointer backing array and interface conversions.
	if err := e.charge(n); err != nil {
		return err
	}
	return e.chargeMemory(32 * n)
}

func (e *interpreter) checkAddition(left, right starlark.Value) error {
	switch x := left.(type) {
	case starlark.String:
		if y, ok := right.(starlark.String); ok {
			if len(x) > e.limits.MaxValueBytes-len(y) {
				return &LimitError{Resource: valueBytesResource, Limit: e.limits.MaxValueBytes}
			}
			return e.reserveString(len(x) + len(y))
		}
	case *starlark.List:
		if y, ok := right.(*starlark.List); ok {
			return e.reserveItems(x.Len() + y.Len())
		}
	case starlark.Tuple:
		if y, ok := right.(starlark.Tuple); ok {
			return e.reserveItems(len(x) + len(y))
		}
	}
	// Big integers of at most MaxIntegerBits can grow by one bit in
	// addition or subtraction. The result check safely rejects that bit.
	return nil
}

func (e *interpreter) checkMultiplication(left, right starlark.Value) error {
	if x, ok := left.(starlark.Int); ok {
		if y, ok := right.(starlark.Int); ok {
			if x.Sign() != 0 && y.Sign() != 0 && x.BigInt().BitLen()+y.BigInt().BitLen() > e.limits.MaxIntegerBits+1 {
				return &LimitError{Resource: "integer bits", Limit: e.limits.MaxIntegerBits}
			}
			return nil
		}
		return e.checkRepeat(right, x)
	}
	if y, ok := right.(starlark.Int); ok {
		return e.checkRepeat(left, y)
	}
	return nil
}

func (e *interpreter) checkRepeat(sequence starlark.Value, count starlark.Int) error {
	var length, limit int
	switch v := sequence.(type) {
	case starlark.String:
		length, limit = len(v), e.limits.MaxValueBytes
	case *starlark.List:
		length, limit = v.Len(), e.limits.MaxItems
	case starlark.Tuple:
		length, limit = len(v), e.limits.MaxItems
	default:
		return nil // numeric multiplication or a type error
	}
	if length == 0 || count.Sign() <= 0 {
		return nil
	}
	n, ok := count.Int64()
	if !ok || n > int64(limit/length) {
		resource := collectionItemsResource
		if _, ok := sequence.(starlark.String); ok {
			resource = valueBytesResource
		}
		return &LimitError{Resource: resource, Limit: limit}
	}
	if _, ok := sequence.(starlark.String); ok {
		return e.reserveString(length * int(n))
	}
	if err := e.reserveItems(length * int(n)); err != nil {
		return err
	}
	return e.chargeRepeatedValue(sequence, int(n))
}

func (e *interpreter) checkShift(op syntax.Token, left, right starlark.Value) error {
	x, ok := left.(starlark.Int)
	if !ok {
		return nil
	}
	n, err := starlark.AsInt32(right)
	if err != nil || n < 0 {
		return fmt.Errorf("invalid shift count")
	}
	if n > e.limits.MaxIntegerBits || op == syntax.LTLT && x.Sign() != 0 && n > e.limits.MaxIntegerBits-x.BigInt().BitLen() {
		return &LimitError{Resource: "integer bits", Limit: e.limits.MaxIntegerBits}
	}
	return nil
}

func (e *interpreter) checkDictUnion(left, right starlark.Value) error {
	x, ok := left.(*starlark.Dict)
	y, okY := right.(*starlark.Dict)
	if !ok || !okY {
		return nil
	}
	n := x.Len() + y.Len()
	if err := e.reserveItems(n); err != nil {
		return err
	}
	for _, d := range []*starlark.Dict{x, y} {
		for _, key := range d.Keys() {
			if err := e.chargeHash(key, n+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *interpreter) index(x, key starlark.Value) (starlark.Value, error) {
	if err := e.chargeValue(x); err != nil {
		return nil, err
	}
	if err := e.chargeValue(key); err != nil {
		return nil, err
	}
	if d, ok := x.(*starlark.Dict); ok {
		if err := e.chargeHash(key, d.Len()+1); err != nil {
			return nil, err
		}
		value, found, err := d.Get(key)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("dictionary key not found")
		}
		return value, nil
	}
	if !operationValue(x) {
		return nil, &UnsupportedError{Reason: "indexing " + x.Type()}
	}
	seq, ok := x.(starlark.Indexable)
	if !ok {
		return nil, fmt.Errorf("%s value does not support indexing", x.Type())
	}
	i, err := starlark.AsInt32(key)
	if err != nil {
		return nil, err
	}
	if i < 0 {
		i += seq.Len()
	}
	if i < 0 || i >= seq.Len() {
		return nil, fmt.Errorf("index out of bounds")
	}
	return seq.Index(i), nil
}

func (e *interpreter) slice(x, lo, hi, stepValue starlark.Value) (starlark.Value, error) {
	if err := e.chargeValue(x); err != nil {
		return nil, err
	}
	if !operationValue(x) {
		return nil, &UnsupportedError{Reason: "slicing " + x.Type()}
	}
	seq, ok := x.(starlark.Sliceable)
	if !ok {
		return nil, fmt.Errorf("%s value does not support slicing", x.Type())
	}
	n := seq.Len()
	step, err := sliceBound(stepValue, 1, 0)
	if err != nil || step == 0 {
		return nil, fmt.Errorf("invalid slice step")
	}
	// A huge stride does not change the resulting zero/one-element
	// sequence. Clamp it before passing it to native slice code.
	step = max(-n-1, min(n+1, step))
	start, end, lower, upper := 0, n, 0, n
	if step < 0 {
		start, end, lower, upper = n-1, -1, -1, n-1
	}
	start, err = sliceBound(lo, start, n)
	if err != nil {
		return nil, err
	}
	end, err = sliceBound(hi, end, n)
	if err != nil {
		return nil, err
	}
	start = max(lower, min(upper, start))
	end = max(lower, min(upper, end))
	if step > 0 {
		end = max(start, end)
	} else {
		end = min(start, end)
	}

	// Materialize range slices as native ranges only if safe: arbitrary
	// strides can overflow rangeValue's start/stop/step arithmetic.
	if x.Type() == "range" {
		return nil, &UnsupportedError{Reason: "slice of range (use a bounded list first)"}
	}
	if _, ok := x.(starlark.String); ok {
		if err := e.reserveString(n); err != nil {
			return nil, err
		}
	} else if err := e.reserveItems(n); err != nil {
		return nil, err
	}
	return e.checkedResult(seq.Slice(start, end, step), nil)
}

func sliceBound(v starlark.Value, fallback, length int) (int, error) {
	if v == nil || v == starlark.None {
		return fallback, nil
	}
	n, err := starlark.AsInt32(v)
	if err != nil {
		return 0, err
	}
	if n < 0 {
		n += length
	}
	return n, nil
}

func (e *interpreter) attribute(x starlark.Value, name string) (starlark.Value, error) {
	if err := e.chargeValue(x); err != nil {
		return nil, err
	}
	if _, ok := x.(interface{ modulefileOpaque() }); ok {
		if attrs, ok := x.(starlark.HasAttrs); ok {
			v, err := attrs.Attr(name)
			if err != nil {
				return nil, err
			}
			if v == nil {
				return nil, fmt.Errorf("unknown attribute %q", name)
			}
			return v, nil
		}
	}
	if !allowedMethod(x, name) {
		return nil, &UnsupportedError{Reason: "attribute " + x.Type() + "." + name}
	}
	attrs, ok := x.(starlark.HasAttrs)
	if !ok {
		return nil, fmt.Errorf("invalid attribute %q", name)
	}
	v, err := attrs.Attr(name)
	if err != nil {
		return nil, err
	}
	if v == nil {
		return nil, fmt.Errorf("unknown attribute %q", name)
	}
	return v, nil
}

func allowedMethod(receiver starlark.Value, name string) bool {
	switch receiver.(type) {
	case starlark.String:
		switch name {
		case "capitalize", "count", "elems", "endswith", "find", "format", "index", "isalnum", "isalpha", "isdigit", "islower",
			"isspace", "istitle", "isupper", "join", "lower", "lstrip", "partition", "removeprefix", "removesuffix",
			"replace", "rfind", "rindex", "rpartition", "rsplit", "rstrip", "split", "splitlines", "startswith", "strip", "title", "upper":
			return true
		}
	case *starlark.List:
		switch name {
		case "append", "clear", "extend", "index", "insert", "pop", "remove":
			return true
		}
	case *starlark.Dict:
		switch name {
		case "clear", "get", "items", "keys", "pop", "popitem", "setdefault", "update", "values":
			return true
		}
	}
	return false
}

// Keep host closures out of the interpreter. Modulefile's call handler only
// accepts its own opaque handles. A universe function must be exactly the
// captured builtin. A method must have an allowlisted native receiver; all
// bound methods reachable by the walker originate at attribute above.
func (e *interpreter) call(call *syntax.CallExpr, fn starlark.Value, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	for _, v := range args {
		if err := e.chargeValue(v); err != nil {
			return nil, err
		}
	}
	for _, kv := range kwargs {
		if len(kv) != 2 {
			return nil, fmt.Errorf("invalid keyword argument")
		}
		if _, ok := kv[0].(starlark.String); !ok {
			return nil, fmt.Errorf("invalid keyword name")
		}
		if err := e.chargeValue(kv); err != nil {
			return nil, err
		}
	}

	if e.external != nil {
		v, handled, err := e.external(e, call, fn, args, kwargs)
		if handled || err != nil {
			return e.checkedResult(v, err)
		}
	}
	builtin, ok := fn.(*starlark.Builtin)
	if !ok {
		return nil, &UnsupportedError{Reason: "call of " + fn.Type()}
	}

	name := builtin.Name()
	if receiver := builtin.Receiver(); receiver != nil {
		if !allowedMethod(receiver, name) {
			return nil, &UnsupportedError{Reason: "method " + receiver.Type() + "." + name}
		}
		if err := e.chargeValue(receiver); err != nil {
			return nil, err
		}
		// These methods need Bazel semantics and preallocation control beyond
		// what the stock Starlark implementations provide.
		if s, ok := receiver.(starlark.String); ok {
			if v, handled, err := e.specialStringMethod(s, name, args, kwargs); handled {
				return e.checkedResult(v, err)
			}
		}
		if err := e.checkMethod(receiver, name, args, kwargs); err != nil {
			return nil, err
		}
	} else {
		if moduleUniverse[name] != builtin {
			return nil, &UnsupportedError{Reason: "unrecognized builtin " + name}
		}
		if err := e.checkBuiltin(name, args, kwargs); err != nil {
			return nil, err
		}
	}
	// print is never connected to host output. Builtins that perform
	// callbacks or unbounded work have been refused before this point.
	thread := &starlark.Thread{Name: "modulefile builtin", Print: func(*starlark.Thread, string) {}}
	result, err := starlark.Call(thread, builtin, args, kwargs)
	return e.checkedResult(result, err)
}

func (e *interpreter) checkMethod(receiver starlark.Value, name string, args starlark.Tuple, kwargs []starlark.Tuple) error {
	switch r := receiver.(type) {
	case starlark.String:
		return e.checkStringMethod(r, name, args, kwargs)
	case *starlark.List:
		return e.checkListMethod(r, name, args)
	case *starlark.Dict:
		return e.checkDictMethod(r, name, args, kwargs)
	}
	return &UnsupportedError{Reason: "method " + name}
}

func (e *interpreter) specialStringMethod(s starlark.String, name string, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, bool, error) {
	switch name {
	case "elems":
		if err := starlark.UnpackPositionalArgs(name, args, kwargs, 0); err != nil {
			return nil, true, err
		}
		if !isASCII(string(s)) {
			return nil, true, &UnsupportedError{Reason: "non-ASCII string.elems"}
		}
		if err := e.reserveItems(len(s)); err != nil {
			return nil, true, err
		}
		items := make([]starlark.Value, len(s))
		for i := range items {
			items[i] = s.Index(i)
		}
		result := starlark.NewList(items)
		result.Freeze()
		return result, true, nil
	case "strip", "lstrip", "rstrip":
		if len(args) == 1 && len(kwargs) == 0 && args[0] == starlark.String("") {
			return s, true, nil
		}
	case "upper", "lower":
		if err := starlark.UnpackPositionalArgs(name, args, kwargs, 0); err != nil {
			return nil, true, err
		}
		if err := e.reserveString(len(s)); err != nil {
			return nil, true, err
		}
		var out strings.Builder
		out.Grow(len(s))
		for i := range len(s) {
			c := s[i]
			if name == "upper" && c >= 'a' && c <= 'z' {
				c -= 'a' - 'A'
			} else if name == "lower" && c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			out.WriteByte(c)
		}
		return starlark.String(out.String()), true, nil
	}
	return nil, false, nil
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// Account for the worst case of repeated substring comparisons in native
// search, including a deliberately colliding rolling hash.
func (e *interpreter) chargeSearch(s, pattern string) error {
	return e.chargeProduct(len(s), 1+(min(len(s), len(pattern))/16))
}

func (e *interpreter) checkStringMethod(receiver starlark.String, name string, args starlark.Tuple, kwargs []starlark.Tuple) error {
	s := string(receiver)
	switch name {
	case "format":
		return e.checkFormat(s, args, kwargs)
	case "join":
		return e.checkJoin(s, args, kwargs)
	case "replace":
		return e.checkReplace(s, args, kwargs)
	case "split", "rsplit":
		return e.checkSplit(s, name, args, kwargs)
	case "splitlines":
		if strings.ContainsRune(s, '\r') {
			return &UnsupportedError{Reason: "splitlines with carriage returns"}
		}
		// Native splitlines has at most len(s)+1 output strings.
		return e.reserveItems(len(s) + 1)
	case "capitalize", "title", "isalnum", "isalpha", "isdigit", "islower", "istitle", "isupper", "isspace":
		if !isASCII(s) {
			return &UnsupportedError{Reason: "non-ASCII string." + name}
		}
	case "partition", "rpartition":
		if err := e.reserveItems(3); err != nil {
			return err
		}
		fallthrough
	case "count", "find", "index", "rfind", "rindex", "strip", "lstrip", "rstrip":
		if !isASCII(s) {
			return &UnsupportedError{Reason: "non-ASCII string." + name}
		}
		if len(args) > 0 {
			if pattern, ok := starlark.AsString(args[0]); ok {
				if err := e.chargeSearch(s, pattern); err != nil {
					return err
				}
			}
		}
	}
	return e.reserveString(len(s))
}

func (e *interpreter) checkJoin(sep string, args starlark.Tuple, kwargs []starlark.Tuple) error {
	var iterable starlark.Iterable
	if err := starlark.UnpackPositionalArgs("join", args, kwargs, 1, &iterable); err != nil {
		return err
	}
	if n := starlark.Len(iterable); n < 0 || n > e.limits.MaxItems {
		return &LimitError{Resource: collectionItemsResource, Limit: e.limits.MaxItems}
	}
	total := 0
	iterator := iterable.Iterate()
	defer iterator.Done()
	var v starlark.Value
	for n := 0; iterator.Next(&v); n++ {
		s, ok := starlark.AsString(v)
		if !ok {
			return fmt.Errorf("join: expected string")
		}
		add := len(s)
		if n != 0 {
			add += len(sep)
		}
		if add > e.limits.MaxValueBytes-total {
			return &LimitError{Resource: valueBytesResource, Limit: e.limits.MaxValueBytes}
		}
		total += add
	}
	return e.reserveString(total)
}

func (e *interpreter) checkReplace(s string, args starlark.Tuple, kwargs []starlark.Tuple) error {
	var old, replacement string
	count := -1
	if err := starlark.UnpackPositionalArgs("replace", args, kwargs, 2, &old, &replacement, &count); err != nil {
		return err
	}
	if old == "" && !isASCII(s) {
		return &UnsupportedError{Reason: "non-ASCII string.replace with empty pattern"}
	}
	if err := e.chargeSearch(s, old); err != nil {
		return err
	}
	occurrences := strings.Count(s, old)
	if count >= 0 {
		occurrences = min(occurrences, count)
	}
	if len(replacement) <= len(old) {
		return e.reserveString(len(s))
	}
	extra := len(replacement) - len(old)
	if occurrences > (e.limits.MaxValueBytes-len(s))/extra {
		return &LimitError{Resource: valueBytesResource, Limit: e.limits.MaxValueBytes}
	}
	return e.reserveString(len(s) + extra*occurrences)
}

func (e *interpreter) checkSplit(s, name string, args starlark.Tuple, kwargs []starlark.Tuple) error {
	var separator starlark.Value
	maxsplit := -1
	if err := starlark.UnpackPositionalArgs(name, args, kwargs, 0, &separator, &maxsplit); err != nil {
		return err
	}
	sep, ok := starlark.AsString(separator)
	if !ok || sep == "" {
		return &UnsupportedError{Reason: "split requires a nonempty string separator"}
	}
	if maxsplit >= e.limits.MaxItems {
		return &LimitError{Resource: collectionItemsResource, Limit: e.limits.MaxItems}
	}
	if maxsplit >= 0 && name == "rsplit" {
		return &UnsupportedError{Reason: "rsplit with a nonnegative maxsplit"}
	}
	if err := e.chargeSearch(s, sep); err != nil {
		return err
	}
	n := strings.Count(s, sep) + 1
	if maxsplit >= 0 {
		n = min(n, maxsplit+1)
	}
	if err := e.reserveItems(n); err != nil {
		return err
	}
	return e.reserveString(len(s))
}

// renderedSize conservatively bounds native formatting, including repeated
// substructures. The chargeValue checks which precede it ensure acyclic data,
// known value types and a finite expanded tree.
func (e *interpreter) renderedSize(v starlark.Value) (int, error) {
	switch x := v.(type) {
	case starlark.String:
		if len(x) > (e.limits.MaxValueBytes-2)/8 {
			return 0, &LimitError{Resource: "rendered value bytes", Limit: e.limits.MaxValueBytes}
		}
		return 2 + 8*len(x), nil
	case starlark.Int:
		return max(16, x.BigInt().BitLen()+2), nil
	case starlark.Float:
		// Fixed-format representation of the largest finite float fits.
		return 330, nil
	case starlark.Bool, starlark.NoneType:
		return 5, nil
	case starlark.Tuple:
		return e.renderedItems(x)
	case *starlark.List:
		items := make(starlark.Tuple, x.Len())
		for i := range items {
			items[i] = x.Index(i)
		}
		return e.renderedItems(items)
	case *starlark.Dict:
		return e.renderedDict(x)
	default:
		return 0, &UnsupportedError{Reason: "rendering " + v.Type()}
	}
}

func (e *interpreter) renderedItems(items starlark.Tuple) (int, error) {
	total := 2
	for _, item := range items {
		size, err := e.renderedSize(item)
		if err != nil {
			return 0, err
		}
		if size+2 > e.limits.MaxValueBytes-total {
			return 0, &LimitError{Resource: "rendered value bytes", Limit: e.limits.MaxValueBytes}
		}
		total += size + 2
	}
	return total, nil
}

func (e *interpreter) renderedDict(d *starlark.Dict) (int, error) {
	total := 2
	for _, item := range d.Items() {
		size, err := e.renderedItems(item)
		if err != nil {
			return 0, err
		}
		if size > e.limits.MaxValueBytes-total {
			return 0, &LimitError{Resource: "rendered value bytes", Limit: e.limits.MaxValueBytes}
		}
		total += size
	}
	return total, nil
}

func (e *interpreter) checkFormat(format string, args starlark.Tuple, kwargs []starlark.Tuple) error {
	// Native formatting does not accept width/precision specifiers, but
	// repeated field references can amplify even a short format string.
	maxSize, kwCost := 0, 0
	for _, v := range args {
		n, err := e.renderedSize(v)
		if err != nil {
			return err
		}
		maxSize = max(maxSize, n)
	}
	for _, kv := range kwargs {
		n, err := e.renderedSize(kv[1])
		if err != nil {
			return err
		}
		maxSize = max(maxSize, n)
		kwCost += len(kv[0].(starlark.String)) + 1
	}
	fields := strings.Count(format, "{")
	if fields > 0 && kwCost > e.limits.MaxWork/fields {
		return &LimitError{Resource: "format field lookup", Limit: e.limits.MaxWork}
	}
	if err := e.charge(kwCost * fields); err != nil {
		return err
	}
	if fields > 0 && maxSize > (e.limits.MaxValueBytes-len(format))/fields {
		return &LimitError{Resource: valueBytesResource, Limit: e.limits.MaxValueBytes}
	}
	// Refuse numeric fields too long for native decimal's int conversion.
	for i := range len(format) {
		if format[i] != '{' {
			continue
		}
		start := i + 1
		end := start
		for end < len(format) && format[end] >= '0' && format[end] <= '9' {
			end++
		}
		if end-start > 9 {
			return &LimitError{Resource: "format index digits", Limit: 9}
		}
	}
	return e.reserveString(len(format) + fields*maxSize)
}

func (e *interpreter) checkInterpolation(format string, arg starlark.Value) error {
	fields := strings.Count(format, "%")
	var args starlark.Tuple
	switch x := arg.(type) {
	case starlark.Tuple:
		args = x
	case *starlark.Dict:
		args = starlark.Tuple{x}
		for _, item := range x.Items() {
			args = append(args, item[1])
		}
		if fields > 0 {
			if err := e.chargeProduct(len(format), x.Len()+1); err != nil {
				return err
			}
			for _, key := range x.Keys() {
				// Every lookup can collide with every entry. Guard repeated
				// mapping field references before entering native formatting.
				if err := e.chargeHash(key, x.Len()+1); err != nil {
					return err
				}
			}
			if err := e.chargeRepeatedValue(x, fields); err != nil {
				return err
			}
		}
	default:
		args = starlark.Tuple{arg}
	}
	size := 0
	for _, v := range args {
		n, err := e.renderedSize(v)
		if err != nil {
			return err
		}
		size = max(size, n)
	}
	if fields > 0 && size > (e.limits.MaxValueBytes-len(format))/fields {
		return &LimitError{Resource: valueBytesResource, Limit: e.limits.MaxValueBytes}
	}
	return e.reserveString(len(format) + fields*size)
}

// knownIterable excludes potentially lazy iterators that have no length bound.
func (e *interpreter) knownIterable(v starlark.Value) (starlark.Iterable, int, error) {
	iterable, ok := v.(starlark.Iterable)
	if !ok || !operationValue(v) {
		return nil, 0, fmt.Errorf("%s is not a bounded iterable", v.Type())
	}
	n := starlark.Len(iterable)
	if n < 0 {
		return nil, 0, &UnsupportedError{Reason: "iterable of unknown length"}
	}
	if err := e.checkItems(n); err != nil {
		return nil, 0, err
	}
	return iterable, n, nil
}

func (e *interpreter) checkBuiltin(name string, args starlark.Tuple, kwargs []starlark.Tuple) error {
	switch name {
	case "hash":
		for _, arg := range args {
			if s, ok := starlark.AsString(arg); ok && !isASCII(s) {
				return &UnsupportedError{Reason: "hash of non-ASCII string"}
			}
		}
		return nil
	case "abs", "bool", "len", "type":
		// These perform only bounded scalar operations on known values.
		return nil
	case "float", "int":
		// Integer parsing is superlinear for large input. Six bits per
		// character is a safe upper bound for any accepted integer base.
		for _, v := range args {
			if s, ok := v.(starlark.String); ok {
				if err := e.checkNumberText(name, s); err != nil {
					return err
				}
			}
		}
		for _, kv := range kwargs {
			if s, ok := kv[1].(starlark.String); ok {
				if err := e.checkNumberText(name, s); err != nil {
					return err
				}
			}
		}
		return nil
	case "range":
		return e.checkRange(args, kwargs)
	case "list", "tuple", "reversed", "enumerate", "all", "any":
		if len(args) == 0 {
			return nil // the builtin validates the argument count
		}
		_, n, err := e.knownIterable(args[0])
		if err != nil {
			return err
		}
		if name == "enumerate" {
			if len(args) > 1 {
				if _, err := starlark.AsInt32(args[1]); err != nil {
					return err
				}
			}
			if err := e.checkItems(2); err != nil {
				return err
			}
			if err := e.chargeMemory(n * 64); err != nil {
				return err
			}
		}
		if name == "all" || name == "any" {
			return e.charge(n)
		}
		return e.reserveItems(n)
	case "zip":
		return e.checkZip(args)
	case "dict":
		return e.checkDictionaryUpdate(nil, args, kwargs)
	case "min", "max", "sorted":
		return e.checkOrdering(name, args, kwargs)
	case "str", "repr", "print", "fail":
		return e.checkRenderCall(name, args, kwargs)
	case "dir", "getattr", "hasattr":
		if len(args) > 0 {
			// Only native receiver types are used here. Opaque extension
			// attributes must go through the explicit attribute path.
			if !operationValue(args[0]) {
				return &UnsupportedError{Reason: name + " on opaque or callable value"}
			}
			// Known native attribute tables are finite. Native getattr
			// may return additional methods, but e.call still checks the
			// receiver and name against the allowlist.
		}
		return nil
	default:
		return &UnsupportedError{Reason: "builtin " + name}
	}
}

func (e *interpreter) checkNumberText(name string, s starlark.String) error {
	if name == "int" && len(s) > e.limits.MaxIntegerBits/6 {
		return &LimitError{Resource: "integer text", Limit: e.limits.MaxIntegerBits / 6}
	}
	return e.charge(len(s))
}

func (e *interpreter) checkRange(args starlark.Tuple, kwargs []starlark.Tuple) error {
	var start, stop, step int
	step = 1
	if err := starlark.UnpackPositionalArgs("range", args, kwargs, 1, &start, &stop, &step); err != nil {
		return err
	}
	// Keep native range arithmetic safe across both 32- and 64-bit hosts.
	for _, arg := range args {
		if _, err := starlark.AsInt32(arg); err != nil {
			return err
		}
	}
	if len(args) == 1 {
		start, stop = 0, start
	}
	if step == 0 {
		return fmt.Errorf("range: step must not be zero")
	}
	var distance, stride int64
	if step > 0 {
		distance, stride = int64(stop)-int64(start), int64(step)
	} else {
		distance, stride = int64(start)-int64(stop), -int64(step)
	}
	if distance <= 0 {
		return nil
	}
	n := (distance-1)/stride + 1
	if n > int64(e.limits.MaxItems) || distance > int64(1<<31-1) {
		return &LimitError{Resource: collectionItemsResource, Limit: e.limits.MaxItems}
	}
	return e.reserveItems(int(n))
}

func (e *interpreter) checkZip(args starlark.Tuple) error {
	if err := e.checkItems(len(args)); err != nil {
		return err
	}
	rows := 0
	for i, arg := range args {
		_, n, err := e.knownIterable(arg)
		if err != nil {
			return err
		}
		if i == 0 || n < rows {
			rows = n
		}
	}
	if err := e.reserveItems(rows); err != nil {
		return err
	}
	if err := e.chargeProduct(rows, len(args)); err != nil {
		return err
	}
	return e.chargeMemory(rows * len(args) * 32)
}

func (e *interpreter) checkOrdering(name string, args starlark.Tuple, kwargs []starlark.Tuple) error {
	// Native ordering functions accept user-defined key callbacks. We
	// reject them, including positional callbacks to sorted.
	var iterable starlark.Value
	if name == "sorted" {
		var key starlark.Value
		var reverse bool
		if err := starlark.UnpackArgs(name, args, kwargs, "iterable", &iterable, "key?", &key, "reverse?", &reverse); err != nil {
			return err
		}
		if key != nil && key != starlark.None {
			return &UnsupportedError{Reason: "sorting key callback"}
		}
	} else {
		var key starlark.Value
		if err := starlark.UnpackArgs(name, nil, kwargs, "key?", &key); err != nil {
			return err
		}
		if key != nil && key != starlark.None {
			return &UnsupportedError{Reason: "ordering key callback"}
		}
		if len(args) == 1 {
			iterable = args[0]
		} else {
			iterable = args
		}
	}
	seq, n, err := e.knownIterable(iterable)
	if err != nil {
		return err
	}
	if name == "sorted" {
		if err := e.reserveItems(n); err != nil {
			return err
		}
	}
	// Bound comparisons against the largest element. Nested dictionaries
	// would permit repeated hash scans during lexicographic comparisons;
	// ordering is deliberately limited to scalar values.
	iter := seq.Iterate()
	defer iter.Done()
	maxCost := 1
	var v starlark.Value
	for iter.Next(&v) {
		switch v.(type) {
		case starlark.String, starlark.Int, starlark.Float, starlark.Bool:
		default:
			return &UnsupportedError{Reason: "ordering non-scalar values"}
		}
		before := e.work
		if err := e.chargeValue(v); err != nil {
			return err
		}
		maxCost = max(maxCost, e.work-before)
	}
	factor := n
	if name == "sorted" {
		log := bits.Len(uint(n))
		factor = n * (1 + 4*log*log)
	}
	return e.chargeProduct(maxCost, factor)
}

func (e *interpreter) checkRenderCall(name string, args starlark.Tuple, kwargs []starlark.Tuple) error {
	sep := ""
	if name == "print" || name == "fail" {
		sep = " "
		if err := starlark.UnpackArgs(name, nil, kwargs, "sep?", &sep); err != nil {
			return err
		}
	}
	total := 6 // includes possible "fail: " prefix
	for i, arg := range args {
		size, err := e.renderedSize(arg)
		if err != nil {
			return err
		}
		if i > 0 {
			size += len(sep)
		}
		if size > e.limits.MaxValueBytes-total {
			return &LimitError{Resource: valueBytesResource, Limit: e.limits.MaxValueBytes}
		}
		total += size
	}
	return e.reserveString(total)
}

// The input has already passed a recursive chargeValue walk. An insertion
// still has to rule out references to its receiver, since those would create
// a cycle only after mutation.
func (e *interpreter) rejectCycle(v, target starlark.Value) error {
	if err := e.charge(1); err != nil {
		return err
	}
	switch x := v.(type) {
	case *starlark.List:
		if x == target {
			return &UnsupportedError{Reason: "cyclic list mutation"}
		}
		for i := range x.Len() {
			if err := e.rejectCycle(x.Index(i), target); err != nil {
				return err
			}
		}
	case starlark.Tuple:
		for _, item := range x {
			if err := e.rejectCycle(item, target); err != nil {
				return err
			}
		}
	case *starlark.Dict:
		if x == target {
			return &UnsupportedError{Reason: "cyclic dictionary mutation"}
		}
		for _, item := range x.Items() {
			if err := e.rejectCycle(item[0], target); err != nil {
				return err
			}
			if err := e.rejectCycle(item[1], target); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *interpreter) checkListMethod(list *starlark.List, name string, args starlark.Tuple) error {
	switch name {
	case "append", "insert":
		index := 0
		if name == "insert" {
			index = 1
		}
		if len(args) <= index {
			return nil // native argument validation
		}
		if err := e.reserveItems(list.Len() + 1); err != nil {
			return err
		}
		return e.rejectCycle(args[index], list)
	case "extend":
		if len(args) == 0 {
			return nil
		}
		seq, n, err := e.knownIterable(args[0])
		if err != nil {
			return err
		}
		if err := e.reserveItems(list.Len() + n); err != nil {
			return err
		}
		iter := seq.Iterate()
		defer iter.Done()
		var v starlark.Value
		for iter.Next(&v) {
			if err := e.rejectCycle(v, list); err != nil {
				return err
			}
		}
	case "remove", "index":
		if len(args) > 0 {
			return e.membershipCost(args[0], list)
		}
	}
	return nil
}

func (e *interpreter) checkDictMethod(dict *starlark.Dict, name string, args starlark.Tuple, kwargs []starlark.Tuple) error {
	switch name {
	case "get", "pop", "setdefault":
		if len(args) == 0 {
			return nil
		}
		if err := e.chargeHash(args[0], dict.Len()+1); err != nil {
			return err
		}
		if name == "setdefault" {
			if err := e.reserveItems(dict.Len() + 1); err != nil {
				return err
			}
			if len(args) > 1 {
				return e.rejectCycle(args[1], dict)
			}
		}
	case "update":
		return e.checkDictionaryUpdate(dict, args, kwargs)
	case "keys", "values", "items":
		if err := e.reserveItems(dict.Len()); err != nil {
			return err
		}
		if name == "items" {
			if err := e.checkItems(2); err != nil {
				return err
			}
			return e.chargeMemory(dict.Len() * 64)
		}
	}
	return nil
}

func (e *interpreter) checkDictionaryUpdate(dict *starlark.Dict, args starlark.Tuple, kwargs []starlark.Tuple) error {
	if len(args) > 1 {
		return fmt.Errorf("dictionary update accepts at most one positional argument")
	}
	n := len(kwargs)
	if dict != nil {
		n += dict.Len()
	}
	if len(args) == 1 {
		_, count, err := e.knownIterable(args[0])
		if err != nil {
			return err
		}
		n += count
	}
	if err := e.reserveItems(n); err != nil {
		return err
	}
	if err := e.chargeMemory(128 * n); err != nil {
		return err
	}
	checkPair := func(key, value starlark.Value) error {
		if err := e.chargeHash(key, n); err != nil {
			return err
		}
		if dict != nil {
			return e.rejectCycle(value, dict)
		}
		return nil
	}
	if len(args) == 1 {
		if other, ok := args[0].(*starlark.Dict); ok {
			for _, item := range other.Items() {
				if err := checkPair(item[0], item[1]); err != nil {
					return err
				}
			}
		} else {
			iter := starlark.Iterate(args[0])
			defer iter.Done()
			var item starlark.Value
			for iter.Next(&item) {
				pair, n, err := e.knownIterable(item)
				if err != nil {
					return err
				}
				if n != 2 {
					return fmt.Errorf("dictionary update element must have two items")
				}
				items := pair.Iterate()
				var key, value starlark.Value
				items.Next(&key)
				items.Next(&value)
				items.Done()
				if err := checkPair(key, value); err != nil {
					return err
				}
			}
		}
	}
	for _, pair := range kwargs {
		if err := checkPair(pair[0], pair[1]); err != nil {
			return err
		}
	}
	return nil
}
