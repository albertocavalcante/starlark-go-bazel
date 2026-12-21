package modulefile

import (
	"context"
	"fmt"

	"go.starlark.net/starlark"
)

// Limits bounds one evaluation, including its included module files. A
// positive setting below the default tightens the limit; zero, negative and
// larger settings use the default safety ceiling.
type Limits struct {
	// MaxBytes is the total size of all input source files (256 KiB).
	MaxBytes int
	// MaxNesting bounds source and evaluated value depth (200).
	MaxNesting int
	// MaxOperators bounds operators within one logical statement (1000).
	MaxOperators int
	// MaxWork bounds charged work units (1,000,000).
	MaxWork int
	// MaxItems bounds the size of any collection (10,000).
	MaxItems int
	// MaxIntegerBits bounds integer magnitude in bits (4096).
	MaxIntegerBits int
	// MaxValueBytes bounds cumulative charged value allocation estimates
	// (32 MiB). This is a deterministic work/allocation budget, not a
	// measurement of process RSS.
	MaxValueBytes int
}

func (l Limits) normalized() Limits {
	return Limits{
		MaxBytes:       ceiling(l.MaxBytes, 256<<10),
		MaxNesting:     ceiling(l.MaxNesting, 200),
		MaxOperators:   ceiling(l.MaxOperators, 1000),
		MaxWork:        ceiling(l.MaxWork, 1_000_000),
		MaxItems:       ceiling(l.MaxItems, 10_000),
		MaxIntegerBits: ceiling(l.MaxIntegerBits, 4096),
		MaxValueBytes:  ceiling(l.MaxValueBytes, 32<<20),
	}
}

func ceiling(value, maximum int) int {
	if value <= 0 || value > maximum {
		return maximum
	}
	return value
}

// LimitError indicates that evaluating the input would exceed a resource
// budget. It does not mean that the input is invalid Bazel syntax.
type LimitError struct {
	Resource string
	Limit    int
}

func (e *LimitError) Error() string {
	return fmt.Sprintf("modulefile %s limit exceeded (%d)", e.Resource, e.Limit)
}

// UnsupportedError identifies syntax or semantics intentionally unsupported by
// the bounded evaluator. No ordinary Starlark execution is attempted.
type UnsupportedError struct {
	Reason string
}

func (e *UnsupportedError) Error() string {
	return "unsupported modulefile input: " + e.Reason
}

func (e *interpreter) charge(n int) error {
	if err := e.ctx.Err(); err != nil {
		return err
	}
	if n < 0 || n > e.limits.MaxWork-e.work {
		return &LimitError{Resource: "work", Limit: e.limits.MaxWork}
	}
	e.work += n
	return nil
}

// chargeProduct bounds the product before multiplying, including overflow.
func (e *interpreter) chargeProduct(a, b int) error {
	if a < 0 || b < 0 || (a > 0 && b > (e.limits.MaxWork-e.work)/a) {
		return &LimitError{Resource: "work", Limit: e.limits.MaxWork}
	}
	return e.charge(a * b)
}

func (e *interpreter) chargeMemory(n int) error {
	if err := e.ctx.Err(); err != nil {
		return err
	}
	if n < 0 || n > e.limits.MaxValueBytes-e.valueBytes {
		return &LimitError{Resource: "value allocation", Limit: e.limits.MaxValueBytes}
	}
	e.valueBytes += n
	return nil
}

const collectionItemsResource = "collection items"

func (e *interpreter) checkItems(n int) error {
	if n < 0 || n > e.limits.MaxItems {
		return &LimitError{Resource: collectionItemsResource, Limit: e.limits.MaxItems}
	}
	return nil
}

func (e *interpreter) checkInteger(v starlark.Int) error {
	if v.BigInt().BitLen() > e.limits.MaxIntegerBits {
		return &LimitError{Resource: "integer bits", Limit: e.limits.MaxIntegerBits}
	}
	return nil
}

// chargeValue counts expanded structure, not just distinct objects. A
// small DAG may be huge when hashed, compared, formatted or copied. Tracking
// active objects also detects cycles introduced through collection mutation.
func (e *interpreter) chargeValue(v starlark.Value) error {
	return e.walkValue(v, 0, nil)
}

func (e *interpreter) walkValue(v starlark.Value, depth int, active []starlark.Value) error {
	if depth > e.limits.MaxNesting {
		return &LimitError{Resource: "value nesting", Limit: e.limits.MaxNesting}
	}
	if err := e.charge(1); err != nil {
		return err
	}
	if err := e.chargeMemory(64); err != nil {
		return err
	}
	switch v := v.(type) {
	case starlark.NoneType, starlark.Bool, starlark.Float, *starlark.Builtin:
		return nil
	case starlark.Int:
		if err := e.checkInteger(v); err != nil {
			return err
		}
		bits := v.BigInt().BitLen()
		if err := e.charge((bits + 63) / 64); err != nil {
			return err
		}
		return e.chargeMemory((bits + 7) / 8)
	case starlark.String:
		if err := e.charge((len(v) + 15) / 16); err != nil {
			return err
		}
		return e.chargeMemory(len(v))
	case *starlark.List:
		if err := e.charge(len(active)); err != nil {
			return err
		}
		if repeatedValue(active, v) {
			return &UnsupportedError{Reason: "cyclic list"}
		}
		return e.walkSequence(v, depth, append(active, v))
	case starlark.Tuple:
		// Tuples cannot be cyclic by themselves. A cycle introduced through
		// a list or dict is detected there; the depth bound is a backstop.
		return e.walkSequence(v, depth, active)
	case *starlark.Dict:
		if err := e.charge(len(active)); err != nil {
			return err
		}
		if repeatedValue(active, v) {
			return &UnsupportedError{Reason: "cyclic dictionary"}
		}
		return e.walkDict(v, depth, append(active, v))
	case interface{ modulefileOpaque() }:
		// Only private directive/extension handles can satisfy this marker.
		return nil
	default:
		// Starlark's range value is private. It is the only additional
		// built-in sequence that the bounded operations may return.
		if seq, ok := v.(starlark.Indexable); ok && v.Type() == "range" {
			if err := e.checkItems(seq.Len()); err != nil {
				return err
			}
			if err := e.charge(seq.Len()); err != nil {
				return err
			}
			return e.chargeMemory(seq.Len() * 64)
		}
		return &UnsupportedError{Reason: "value type outside the bounded evaluator"}
	}
}

func repeatedValue(active []starlark.Value, v starlark.Value) bool {
	for _, previous := range active {
		// active contains only comparable list and dictionary pointers.
		if previous == v {
			return true
		}
	}
	return false
}

func (e *interpreter) walkSequence(seq starlark.Indexable, depth int, active []starlark.Value) error {
	if err := e.checkItems(seq.Len()); err != nil {
		return err
	}
	if err := e.chargeMemory(64 + seq.Len()*16); err != nil {
		return err
	}
	for i := range seq.Len() {
		if err := e.walkValue(seq.Index(i), depth+1, active); err != nil {
			return err
		}
	}
	return nil
}

func (e *interpreter) walkDict(d *starlark.Dict, depth int, active []starlark.Value) error {
	if err := e.checkItems(d.Len()); err != nil {
		return err
	}
	// Reserve for the entries, and for the temporary Items result, before
	// asking Starlark to allocate it.
	if err := e.chargeMemory(128 + d.Len()*128); err != nil {
		return err
	}
	for _, item := range d.Items() {
		if err := e.walkValue(item[0], depth+1, active); err != nil {
			return err
		}
		if err := e.walkValue(item[1], depth+1, active); err != nil {
			return err
		}
	}
	return nil
}

// chargeHash accounts for expanded keys and a worst-case full collision scan
// before calling the dictionary/hash implementation.
func (e *interpreter) chargeHash(key starlark.Value, entries int) error {
	before := e.work
	if err := e.chargeValue(key); err != nil {
		return err
	}
	return e.chargeProduct(e.work-before, entries+1)
}

func (e *interpreter) setDictKey(d *starlark.Dict, key, value starlark.Value) error {
	// Conservatively bound insertions at capacity even if the key might
	// replace an existing entry. This avoids an unchecked lookup at the cap.
	if err := e.checkItems(d.Len() + 1); err != nil {
		return err
	}
	if err := e.chargeHash(key, d.Len()); err != nil {
		return err
	}
	if err := e.chargeMemory(128); err != nil {
		return err
	}
	return d.SetKey(key, value)
}

func contextOrBackground(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}
