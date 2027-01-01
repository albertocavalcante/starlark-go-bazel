// Package types provides core Starlark types for Bazel's dialect.
//
// This file implements Bazel's depset (nested set) type.
// Reference: bazel/src/main/java/com/google/devtools/build/lib/collect/nestedset/Depset.java
// Reference: bazel/src/main/java/com/google/devtools/build/lib/collect/nestedset/Order.java
// Reference: bazel/src/main/java/com/google/devtools/build/lib/collect/nestedset/NestedSet.java
package types

import (
	"errors"
	"fmt"
	"hash/maphash"
	"slices"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	"go.starlark.net/syntax"
)

// Order represents the traversal order of a depset.
// Reference: Order.java lines 104-108
type Order int

const (
	// OrderDefault is an unspecified (but deterministic) traversal order.
	// In Starlark it is called "default"; its older deprecated name is "stable".
	// Reference: Order.java line 105 - STABLE_ORDER("default")
	OrderDefault Order = iota

	// OrderPostorder is a left-to-right post-ordering.
	// Recursively traverses all children leftmost-first, then the direct elements leftmost-first.
	// In Starlark it is called "postorder"; its older deprecated name is "compile".
	// Reference: Order.java lines 26-35, line 106 - COMPILE_ORDER("postorder")
	OrderPostorder

	// OrderPreorder is a left-to-right pre-ordering.
	// Traverses the direct elements leftmost-first, then recursively traverses the children leftmost-first.
	// In Starlark it is called "preorder"; its older deprecated name is "naive_link".
	// Reference: Order.java lines 89-101, line 108 - NAIVE_LINK_ORDER("preorder")
	OrderPreorder

	// OrderTopological is a topological ordering from the root down to the leaves.
	// There is no left-to-right guarantee.
	// In Starlark it is called "topological"; its older deprecated name is "link".
	// Reference: Order.java lines 37-87, line 107 - LINK_ORDER("topological")
	OrderTopological
)

// String returns the Starlark name for the order.
// Reference: Order.java getStarlarkName()
func (o Order) String() string {
	switch o {
	case OrderDefault:
		return "default"
	case OrderPostorder:
		return "postorder"
	case OrderPreorder:
		return "preorder"
	case OrderTopological:
		return "topological"
	default:
		return "unknown"
	}
}

// ParseOrder parses a string into an Order.
// Reference: Order.java parse()
func ParseOrder(s string) (Order, error) {
	switch s {
	case "default":
		return OrderDefault, nil
	case "postorder":
		return OrderPostorder, nil
	case "preorder":
		return OrderPreorder, nil
	case "topological":
		return OrderTopological, nil
	default:
		return OrderDefault, fmt.Errorf("invalid order: %s", s)
	}
}

// IsCompatible returns true if two orders can be merged.
// An order is compatible with itself (reflexivity) and all orders are compatible
// with OrderDefault; the rest of the combinations are incompatible.
// Reference: Order.java isCompatible() lines 184-186
func (o Order) IsCompatible(other Order) bool {
	return o == other || o == OrderDefault || other == OrderDefault
}

// Depset represents a Bazel depset (nested set).
// A depset is an immutable collection that supports efficient union operations.
// Elements are deduplicated during iteration (to_list), not at construction time.
//
// Reference: Depset.java lines 43-56
// "A Depset is a Starlark value that wraps a NestedSet"
// "Every call to depset returns a distinct instance equal to no other"
type Depset struct {
	order      Order
	direct     []starlark.Value // Direct elements (leaves)
	transitive []*Depset        // Transitive depsets (non-leaves), without empty ones
	elemType   string           // Type name of elements ("" for empty)
}

// Compile-time interface checks
var (
	_ starlark.Value      = (*Depset)(nil)
	_ starlark.HasAttrs   = (*Depset)(nil)
	_ starlark.Comparable = (*Depset)(nil)
)

// NewDepset creates a new Depset with the given order, direct elements, and transitive depsets.
// This is the Go API for creating depsets programmatically.
// If nothing is added to a single transitive depset of the same order, the result
// is that depset.
// Reference: Depset.java fromDirectAndTransitive() lines 353-405
func NewDepset(order Order, direct []starlark.Value, transitive []*Depset) (*Depset, error) {
	d := &Depset{order: order, direct: slices.Clone(direct)}

	// Determine and validate element type
	// Reference: Depset.java fromDirectAndTransitive() lines 359-377
	for _, elem := range d.direct {
		if err := checkElement(elem); err != nil {
			return nil, err
		}
		if err := d.checkAndSetType(elementType(elem)); err != nil {
			return nil, err
		}
	}

	// Add transitive sets, checking type and order compatibility
	// Reference: Depset.java fromDirectAndTransitive() lines 379-390
	seen := make(map[*Depset]bool, len(transitive))
	for _, t := range transitive {
		if t.isEmpty() {
			continue
		}
		// Reference: Depset.java lines 383-387
		if !order.IsCompatible(t.order) {
			return nil, fmt.Errorf("Order '%s' is incompatible with order '%s'",
				order.String(), t.order.String())
		}
		if err := d.checkAndSetType(t.elemType); err != nil {
			return nil, err
		}
		if !seen[t] {
			seen[t] = true
			d.transitive = append(d.transitive, t)
		}
	}

	if len(d.direct) == 0 && len(d.transitive) == 1 && d.transitive[0].order == order {
		return d.transitive[0], nil
	}
	return d, nil
}

// checkElement fails for a list and a dict, and for a value that can change.
// Reference: Depset.java checkElement() lines 125-152
func checkElement(elem starlark.Value) error {
	if !isImmutable(elem) {
		return errors.New("depset elements must not be mutable values")
	}
	switch elem.(type) {
	case *starlark.List, *starlark.Dict:
		return fmt.Errorf("depsets cannot contain items of type '%s'", elem.Type())
	}
	return nil
}

// isImmutable reports whether neither the value nor a value inside it can change.
// Bazel also says no for a range and for its own functions, such as len.
func isImmutable(value starlark.Value) bool {
	switch value := value.(type) {
	case *starlark.List, *starlark.Dict, *starlark.Set:
		// A frozen value has frozen contents.
		return isFrozen(value)
	case *starlark.Builtin:
		return false
	case starlark.Tuple:
		return !slices.ContainsFunc(value, isMutable)
	case *starlarkstruct.Struct, *ProviderInstance:
		return !slices.ContainsFunc(fields(value), isMutable)
	}
	return value.Type() != "range"
}

// fields returns the values of the fields of a struct, sorted by name.
func fields(value starlark.Value) []starlark.Value {
	object, ok := value.(starlark.HasAttrs)
	if !ok {
		return nil
	}
	var values []starlark.Value
	for _, name := range object.AttrNames() {
		if field, err := object.Attr(name); err == nil && field != nil {
			values = append(values, field)
		}
	}
	return values
}

// isFrozen reports whether a list, dict or set is frozen. They only tell when
// something changes them, so this makes a change that keeps the contents.
func isFrozen(value starlark.Value) bool {
	var err error
	switch value := value.(type) {
	case *starlark.List:
		if value.Len() > 0 {
			err = value.SetIndex(0, value.Index(0))
		} else {
			err = value.Clear()
		}
	case *starlark.Dict:
		if value.Len() > 0 {
			key := first(value)
			element, _, _ := value.Get(key) // The key is from this dict.
			err = value.SetKey(key, element)
		} else {
			err = value.Clear()
		}
	case *starlark.Set:
		if value.Len() > 0 {
			err = value.Insert(first(value))
		} else {
			err = value.Clear()
		}
	}
	// The change also fails while a loop iterates over the value.
	return err != nil && strings.Contains(err.Error(), "frozen")
}

// first returns the first element of a value that is not empty.
func first(value starlark.Iterable) starlark.Value {
	iter := value.Iterate()
	defer iter.Done()
	var element starlark.Value
	iter.Next(&element)
	return element
}

func isMutable(value starlark.Value) bool { return !isImmutable(value) }

// elementType is the type that all elements of a depset have in common. The
// instances of all providers have the type struct.
func elementType(elem starlark.Value) string {
	if _, ok := elem.(*ProviderInstance); ok {
		return "struct"
	}
	return elem.Type()
}

// checkAndSetType fails if the depset has elements of another type.
// Reference: Depset.java checkType() lines 181-193
func (d *Depset) checkAndSetType(elemType string) error {
	if d.elemType == "" {
		d.elemType = elemType
	} else if d.elemType != elemType {
		return fmt.Errorf("cannot add an item of type '%s' to a depset of '%s'",
			elemType, d.elemType)
	}
	return nil
}

// isEmpty returns true if the depset has no elements.
// Reference: Depset.java isEmpty() line 283
func (d *Depset) isEmpty() bool {
	return len(d.direct) == 0 && len(d.transitive) == 0
}

// String returns the Starlark representation.
// Reference: Depset.java repr() lines 319-328
func (d *Depset) String() string {
	var sb strings.Builder
	sb.WriteString("depset(")

	// Get flattened list for repr
	list := d.ToList()
	sb.WriteString("[")
	for i, v := range list {
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString(v.String())
	}
	sb.WriteString("]")

	// Only show order if not default
	// Reference: Depset.java repr() lines 322-325
	if d.order != OrderDefault {
		sb.WriteString(", order = ")
		sb.WriteString("\"")
		sb.WriteString(d.order.String())
		sb.WriteString("\"")
	}
	sb.WriteString(")")
	return sb.String()
}

// Type returns "depset".
func (d *Depset) Type() string { return "depset" }

// Freeze is a no-op since depsets are immutable from creation.
// Reference: Depset.java is marked @Immutable (line 113-114) and isImmutable() returns true (line 314)
func (d *Depset) Freeze() {}

// Truth returns true if the depset is non-empty.
// Reference: Depset.java truth() line 288-290
// "a depset is True if and only if it is non-empty; this check is an O(1) operation"
func (d *Depset) Truth() starlark.Bool {
	return starlark.Bool(!d.isEmpty())
}

// Hash agrees with the equality of depsets, so that a depset can be the key of a dict.
func (d *Depset) Hash() (uint32, error) {
	if d.isEmpty() {
		return uint32(d.order), nil //nolint:gosec // G115: there are four orders.
	}
	return uint32(maphash.Comparable(hashSeed, d)), nil //nolint:gosec // G115: any 32 bits will do.
}

// hashSeed is for hashing the address of a depset.
var hashSeed = maphash.MakeSeed()

// CompareSameType implements equality comparison.
func (d *Depset) CompareSameType(op syntax.Token, y starlark.Value, depth int) (bool, error) {
	other := y.(*Depset)
	switch op {
	case syntax.EQL:
		return d.equal(other), nil
	case syntax.NEQ:
		return !d.equal(other), nil
	default:
		return false, fmt.Errorf("depset does not support %s", op)
	}
}

// equal reports whether both are the same depset, or are empty with the same
// order. Two depsets with the same elements are not equal.
func (d *Depset) equal(other *Depset) bool {
	return d == other || d.isEmpty() && other.isEmpty() && d.order == other.order
}

// Attr returns an attribute of the depset.
func (d *Depset) Attr(name string) (starlark.Value, error) {
	switch name {
	case "to_list":
		return starlark.NewBuiltin("depset.to_list", d.toListMethod), nil
	default:
		return nil, starlark.NoSuchAttrError(fmt.Sprintf("depset has no attribute %q", name))
	}
}

// AttrNames returns the list of attribute names.
func (d *Depset) AttrNames() []string {
	return []string{"to_list"}
}

// toListMethod is the Starlark method depset.to_list().
// Reference: Depset.java toListForStarlark() lines 348-350
func (d *Depset) toListMethod(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if err := starlark.UnpackArgs("depset.to_list", args, kwargs); err != nil {
		return nil, err
	}
	list := d.ToList()
	return starlark.NewList(list), nil
}

// ToList returns the elements of the depset as a slice, with duplicates removed.
// The order of elements depends on the depset's traversal order.
// Reference: NestedSet.java toList() line 484 and actualChildrenToList() lines 492-501
func (d *Depset) ToList() []starlark.Value {
	w := walker{depsets: map[*Depset]bool{}, elements: map[uint32][]starlark.Value{}}
	w.walk(d)
	if d.order == OrderTopological {
		slices.Reverse(w.result)
	}
	return w.result
}

// walker collects the elements of a depset.
type walker struct {
	depsets  map[*Depset]bool            // The depsets that were visited
	elements map[uint32][]starlark.Value // The elements that were added, by hash
	result   []starlark.Value
}

// walk adds the elements of a depset and of its transitive depsets. The position
// of its direct elements depends on its own order, not on the order of the
// depset that contains it. A topological depset is walked backwards, because
// ToList reverses the result.
// Reference: NestedSet.java constructor lines 186-198 and walk() lines 621-631
func (w *walker) walk(d *Depset) {
	// Without this check, a depset that is reachable along many paths would be
	// walked once for each path.
	if w.depsets[d] {
		return
	}
	w.depsets[d] = true

	if d.order == OrderPreorder {
		w.addAll(d.direct)
	}
	if d.order == OrderTopological {
		for _, t := range slices.Backward(d.transitive) {
			w.walk(t)
		}
		for _, elem := range slices.Backward(d.direct) {
			w.add(elem)
		}
		return
	}
	for _, t := range d.transitive {
		w.walk(t)
	}
	if d.order != OrderPreorder {
		w.addAll(d.direct)
	}
}

func (w *walker) addAll(elems []starlark.Value) {
	for _, elem := range elems {
		w.add(elem)
	}
}

// add adds an element to the result, unless an equal one is there.
func (w *walker) add(elem starlark.Value) {
	h := elementHash(elem, maxHashDepth)
	for _, v := range w.elements[h] {
		if eq, err := starlark.Equal(v, elem); err == nil && eq {
			return
		}
	}
	w.elements[h] = append(w.elements[h], elem)
	w.result = append(w.result, elem)
}

// maxHashDepth stops elementHash in a list that contains itself.
const maxHashDepth = 4

// elementHash is a hash for every element, also for one that holds a frozen list
// or dict, which have none. Equal elements have the same hash.
func elementHash(elem starlark.Value, depth int) uint32 {
	if h, err := elem.Hash(); err == nil {
		return h
	}
	var parts []starlark.Value
	switch elem := elem.(type) {
	case *starlark.List:
		parts = slices.Collect(elem.Elements())
	case starlark.Tuple:
		parts = elem
	case *starlarkstruct.Struct, *ProviderInstance:
		parts = fields(elem)
	case starlark.Sequence:
		// The order of a dict does not matter for its equality.
		return uint32(elem.Len()) //nolint:gosec // G115: any 32 bits will do.
	}
	h := uint32(len(parts)) //nolint:gosec // G115: any 32 bits will do.
	if depth == 0 {
		return h
	}
	for _, part := range parts {
		h = h*31 + elementHash(part, depth-1)
	}
	return h
}

// Order returns the depset's traversal order.
func (d *Depset) Order() Order {
	return d.order
}

// ElementType returns the type name of the depset's elements.
// Returns "" for empty depsets.
// Reference: Depset.java getElementType() lines 292-297
func (d *Depset) ElementType() string {
	return d.elemType
}

// DirectItems returns the direct items in the depset.
// Reference: NestedSet.java getLeaves() lines 715-728
func (d *Depset) DirectItems() []starlark.Value {
	result := make([]starlark.Value, len(d.direct))
	copy(result, d.direct)
	return result
}

// TransitiveSets returns the transitive depsets.
// Reference: NestedSet.java getNonLeaves() lines 696-709
func (d *Depset) TransitiveSets() []*Depset {
	result := make([]*Depset, len(d.transitive))
	copy(result, d.transitive)
	return result
}

// DepsetBuiltin is the depset() constructor for Starlark.
// Signature: depset(direct=None, order="default", transitive=None)
// Reference: Depset.java DepsetLibrary.depset() lines 571-631
func DepsetBuiltin(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		direct     starlark.Value = starlark.None
		orderStr                  = "default"
		transitive starlark.Value = starlark.None
	)

	if len(args) > 2 {
		return nil, fmt.Errorf("depset() accepts no more than 2 positional arguments but got %d", len(args))
	}

	// Reference: Depset.java DepsetLibrary parameter definitions lines 598-624
	// Parameters are: direct (positional or keyword), order (keyword), transitive (keyword-only)
	if err := starlark.UnpackArgs("depset", args, kwargs,
		"direct?", &direct,
		"order?", &orderStr,
		"transitive??", &transitive,
	); err != nil {
		return nil, err
	}

	// Parse order
	// Reference: Depset.java depset() lines 526-530
	order, err := ParseOrder(orderStr)
	if err != nil {
		return nil, err
	}

	// Reference: Depset.java line 536 - Sequence.noneableCast(direct, Object.class, "direct")
	directSlice, err := sequence("direct", direct)
	if err != nil {
		return nil, err
	}

	// Reference: Depset.java line 537 - Sequence.noneableCast(transitive, Depset.class, "transitive")
	transitiveValues, err := sequence("transitive", transitive)
	if err != nil {
		return nil, err
	}
	transitiveSlice := make([]*Depset, len(transitiveValues))
	for i, value := range transitiveValues {
		ds, ok := value.(*Depset)
		if !ok {
			return nil, fmt.Errorf("at index %d of transitive, got element of type %s, want depset", i, value.Type())
		}
		transitiveSlice[i] = ds
	}

	return NewDepset(order, directSlice, transitiveSlice)
}

// sequence returns the elements of a list, a tuple or a range. It fails for other
// values that can be iterated, such as a dict. None has no elements.
func sequence(param string, value starlark.Value) ([]starlark.Value, error) {
	if value == starlark.None {
		return nil, nil
	}
	seq, isSequence := value.(starlark.Sequence)
	if _, isIndexable := value.(starlark.Indexable); !isSequence || !isIndexable {
		return nil, fmt.Errorf("in call to depset(), parameter '%s' got value of type '%s', want 'sequence or NoneType'",
			param, value.Type())
	}
	return slices.Collect(starlark.Elements(seq)), nil
}

// DepsetUnion creates a new depset that is the union of two depsets.
// This is an O(1) operation that creates a new depset with both inputs as transitive members.
func DepsetUnion(a, b *Depset) (*Depset, error) {
	// Determine the resulting order
	order := a.order
	if order == OrderDefault {
		order = b.order
	}
	return NewDepset(order, nil, []*Depset{a, b})
}

// DepsetOf creates a depset from a slice of values with default order.
func DepsetOf(items []starlark.Value) (*Depset, error) {
	return NewDepset(OrderDefault, items, nil)
}
