package modulefile

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

// callHandler is the trusted in-package module directive dispatcher. The
// bool distinguishes a handled module directive from an ordinary operation.
type callHandler func(e *interpreter, call *syntax.CallExpr, fn starlark.Value, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, bool, error)

type interpreter struct {
	ctx             context.Context
	limits          Limits
	external        callHandler
	allowKwargs     bool
	allowIncludeDev bool

	work          int
	valueBytes    int
	inputBytes    int
	fileDepth     int
	exprDepth     int
	topLevelCall  *syntax.CallExpr
	includeGuard  bool
	directInclude *syntax.CallExpr
	hiddenOctal   bool // in the file that validateFile checks
}

func newInterpreter(ctx context.Context, limits Limits, external callHandler) *interpreter {
	return &interpreter{
		ctx:             contextOrBackground(ctx),
		limits:          limits.normalized(),
		external:        external,
		allowKwargs:     true,
		allowIncludeDev: true,
	}
}

// moduleUniverse captures the Bazel-like core names before any consumer can
// mutate starlark.Universe. Operations still check a separate, deliberately
// bounded implementation for every builtin invocation.
var moduleUniverse = func() starlark.StringDict {
	names := strings.Fields("None True False abs all any bool dict dir enumerate fail float getattr hasattr hash int len list max min print range repr reversed sorted str tuple type zip")
	builtins := make(starlark.StringDict, len(names))
	for _, name := range names {
		builtins[name] = starlark.Universe[name]
	}
	return builtins
}()

// A lexical scope reserves all of its assignment targets before evaluation.
// A reserved but nil value shadows an outer name and cannot be read until
// assignment. Comprehensions have their own scope, with the first iterable
// evaluated in the surrounding scope.
type scope struct {
	outer  *scope
	values starlark.StringDict
}

func (e *interpreter) lookup(s *scope, name string) (starlark.Value, bool, error) {
	for ; s != nil; s = s.outer {
		if err := e.charge(1 + len(name)/16); err != nil {
			return nil, false, err
		}
		if v, ok := s.values[name]; ok {
			return v, true, nil
		}
	}
	return nil, false, nil
}

// positionedError preserves the original typed error for errors.As/Is.
type positionedError struct {
	pos syntax.Position
	err error
}

func (e *positionedError) Error() string { return fmt.Sprintf("%s: %v", e.pos, e.err) }
func (e *positionedError) Unwrap() error { return e.err }

func atNode(n syntax.Node, err error) error {
	if err == nil {
		return nil
	}
	var positioned *positionedError
	if errors.As(err, &positioned) {
		return err
	}
	return &positionedError{pos: syntax.Start(n), err: err}
}

func (e *interpreter) runFile(filename string, src []byte, globals starlark.StringDict) error {
	if e.fileDepth >= e.limits.MaxNesting {
		return &LimitError{Resource: "included file nesting", Limit: e.limits.MaxNesting}
	}
	e.fileDepth++
	previousCall := e.topLevelCall
	e.topLevelCall = nil
	defer func() {
		e.fileDepth--
		e.topLevelCall = previousCall
	}()

	if err := e.preflight(src); err != nil {
		return fmt.Errorf("%s: %w", filename, err)
	}
	// Pass a non-nil byte slice even when empty: syntax.Parse interprets
	// a nil src interface as a request to read a file from disk.
	if src == nil {
		src = []byte{}
	}
	src, hidden, err := hideOctalEscapes(src)
	if err != nil {
		return fmt.Errorf("%s: %w", filename, err)
	}
	file, err := (&syntax.FileOptions{}).Parse(filename, src, 0)
	if err != nil {
		return err
	}
	if err := e.ctx.Err(); err != nil {
		return err
	}
	env := &scope{
		values: make(starlark.StringDict),
		outer:  &scope{values: globals, outer: &scope{values: moduleUniverse}},
	}
	e.hiddenOctal = hidden
	// Use the upstream syntax parser, but resolve names ourselves. The
	// general resolver computes edit-distance spelling hints for every
	// undefined name against all declared names. That pre-evaluation work
	// cannot be charged or canceled and can be made quadratic.
	if err := e.validateFile(file, env); err != nil {
		return err
	}
	for _, stmt := range file.Stmts {
		e.topLevelCall = nil
		if expr, ok := stmt.(*syntax.ExprStmt); ok {
			e.topLevelCall, _ = unparenExpr(expr.X).(*syntax.CallExpr)
		}
		if err := e.exec(stmt, env); err != nil {
			return err
		}
	}
	return e.ctx.Err()
}

// declareTarget reserves a (possibly destructured) assignment target. Only
// comprehension scopes permit the same variable to be assigned repeatedly.
func (e *interpreter) declareTarget(target syntax.Expr, env *scope, repeated bool) error {
	return e.visitTarget(target, func(id *syntax.Ident) error {
		if repeated && e.includeGuard && id.Name == directiveInclude {
			return &UnsupportedError{Reason: "include must be called directly at top level"}
		}
		_, exists := env.values[id.Name]
		if exists && !repeated {
			return fmt.Errorf("cannot reassign %q", id.Name)
		}
		if !exists {
			if err := e.checkItems(len(env.values) + 1); err != nil {
				return err
			}
			if err := e.chargeMemory(128 + len(id.Name)); err != nil {
				return err
			}
			env.values[id.Name] = nil
		}
		return nil
	})
}

func (e *interpreter) visitTarget(target syntax.Expr, fn func(*syntax.Ident) error) error {
	if err := e.charge(1); err != nil {
		return err
	}
	switch target := unparenExpr(target).(type) {
	case *syntax.Ident:
		if err := checkIdentifier(target.Name); err != nil {
			return err
		}
		return fn(target)
	case *syntax.TupleExpr:
		for _, item := range target.List {
			if err := e.visitTarget(item, fn); err != nil {
				return err
			}
		}
	case *syntax.ListExpr:
		for _, item := range target.List {
			if err := e.visitTarget(item, fn); err != nil {
				return err
			}
		}
	default:
		return &UnsupportedError{Reason: "only identifier or destructuring assignment targets are supported"}
	}
	return nil
}

func (e *interpreter) validateFile(file *syntax.File, env *scope) error {
	if err := e.checkItems(len(file.Stmts)); err != nil {
		return err
	}
	for _, stmt := range file.Stmts {
		switch stmt := stmt.(type) {
		case *syntax.AssignStmt:
			if stmt.Op != syntax.EQ {
				return atNode(stmt, &UnsupportedError{Reason: "augmented assignment is not permitted"})
			}
			if err := e.declareTarget(stmt.LHS, env, false); err != nil {
				return atNode(stmt, err)
			}
		case *syntax.ExprStmt:
		default:
			return atNode(stmt, &UnsupportedError{Reason: "only top-level assignments and expression statements are permitted"})
		}
	}
	// The MODULE syntax checker treats include specially until a direct
	// global assignment of that name. Validate even unreachable references
	// before the interpreter can invoke any include reader.
	_, e.includeGuard = env.outer.values[directiveInclude]
	defer func() {
		e.includeGuard = false
		e.directInclude = nil
	}()
	for _, stmt := range file.Stmts {
		e.directInclude = nil
		var x syntax.Expr
		switch stmt := stmt.(type) {
		case *syntax.AssignStmt:
			x = stmt.RHS
		case *syntax.ExprStmt:
			x = stmt.X
			if e.includeGuard {
				if call, ok := unparenExpr(x).(*syntax.CallExpr); ok {
					if id, ok := unparenExpr(call.Fn).(*syntax.Ident); ok && id.Name == directiveInclude {
						if err := e.validateIncludeCall(call, env); err != nil {
							return atNode(call, err)
						}
						e.directInclude = call
					}
				}
			}
		}
		if err := e.validateExpr(x, env, 0); err != nil {
			return err
		}
		if assign, ok := stmt.(*syntax.AssignStmt); ok && e.includeGuard {
			if id, ok := unparenExpr(assign.LHS).(*syntax.Ident); ok && id.Name == directiveInclude {
				e.includeGuard = false
			} else if err := e.visitTarget(assign.LHS, func(id *syntax.Ident) error {
				if id.Name == directiveInclude {
					return &UnsupportedError{Reason: "include must be called directly at top level"}
				}
				return nil
			}); err != nil {
				return atNode(assign.LHS, err)
			}
		}
	}
	return nil
}

func (e *interpreter) declareComp(x *syntax.Comprehension, env *scope) (*scope, error) {
	inner := &scope{values: make(starlark.StringDict), outer: env}
	for _, clause := range x.Clauses {
		if clause, ok := clause.(*syntax.ForClause); ok {
			if err := e.declareTarget(clause.Vars, inner, true); err != nil {
				return nil, atNode(clause, err)
			}
		}
	}
	return inner, nil
}

// validateExpr checks names and call syntax in all branches, not only those
// evaluated later. This preserves static undefined-name and syntax failures
// even in dead conditional expressions.
func (e *interpreter) validateExpr(x syntax.Expr, env *scope, depth int) error {
	if x == nil {
		return nil
	}
	if depth > e.limits.MaxNesting {
		return atNode(x, &LimitError{Resource: "expression nesting", Limit: e.limits.MaxNesting})
	}
	if err := e.charge(1); err != nil {
		return atNode(x, err)
	}
	validate := func(expr syntax.Expr) error {
		return e.validateExpr(expr, env, depth+1)
	}
	switch x := x.(type) {
	case *syntax.Ident:
		if err := checkIdentifier(x.Name); err != nil {
			return atNode(x, err)
		}
		if e.includeGuard && x.Name == directiveInclude {
			return atNode(x, &UnsupportedError{Reason: "include must be called directly at top level"})
		}
		_, ok, err := e.lookup(env, x.Name)
		if err != nil {
			return atNode(x, err)
		}
		if !ok {
			return atNode(x, fmt.Errorf("undefined: %s", x.Name))
		}
	case *syntax.Literal:
		return atNode(x, e.validateLiteral(x))
	case *syntax.ParenExpr:
		return validate(x.X)
	case *syntax.UnaryExpr:
		return validate(x.X)
	case *syntax.BinaryExpr:
		if err := validate(x.X); err != nil {
			return err
		}
		return validate(x.Y)
	case *syntax.DotExpr:
		if err := checkIdentifier(x.Name.Name); err != nil {
			return atNode(x.Name, err)
		}
		return validate(x.X)
	case *syntax.IndexExpr:
		if err := validate(x.X); err != nil {
			return err
		}
		return validate(x.Y)
	case *syntax.SliceExpr:
		for _, child := range []syntax.Expr{x.X, x.Lo, x.Hi, x.Step} {
			if err := validate(child); err != nil {
				return err
			}
		}
	case *syntax.CondExpr:
		for _, child := range []syntax.Expr{x.Cond, x.True, x.False} {
			if err := validate(child); err != nil {
				return err
			}
		}
	case *syntax.TupleExpr:
		return e.validateExprs(x.List, env, depth+1)
	case *syntax.ListExpr:
		return e.validateExprs(x.List, env, depth+1)
	case *syntax.DictExpr:
		return e.validateExprs(x.List, env, depth+1)
	case *syntax.DictEntry:
		if err := validate(x.Key); err != nil {
			return err
		}
		return validate(x.Value)
	case *syntax.CallExpr:
		return e.validateCall(x, env, depth+1)
	case *syntax.Comprehension:
		if len(x.Clauses) > e.limits.MaxNesting {
			return atNode(x, &LimitError{Resource: "comprehension nesting", Limit: e.limits.MaxNesting})
		}
		first, ok := x.Clauses[0].(*syntax.ForClause)
		if !ok {
			return atNode(x, &UnsupportedError{Reason: "unexpected comprehension syntax"})
		}
		if err := validate(first.X); err != nil {
			return err
		}
		inner, err := e.declareComp(x, env)
		if err != nil {
			return err
		}
		for _, clause := range x.Clauses[1:] {
			switch clause := clause.(type) {
			case *syntax.ForClause:
				if err := e.validateExpr(clause.X, inner, depth+1); err != nil {
					return err
				}
			case *syntax.IfClause:
				if err := e.validateExpr(clause.Cond, inner, depth+1); err != nil {
					return err
				}
			}
		}
		return e.validateExpr(x.Body, inner, depth+1)
	default:
		return atNode(x, &UnsupportedError{Reason: "expression syntax is unsupported"})
	}
	return nil
}

func (e *interpreter) validateExprs(exprs []syntax.Expr, env *scope, depth int) error {
	if err := e.checkItems(len(exprs)); err != nil {
		return err
	}
	for _, expr := range exprs {
		if err := e.validateExpr(expr, env, depth); err != nil {
			return err
		}
	}
	return nil
}

func checkIdentifier(name string) error {
	if len(name) > 256 {
		return &LimitError{Resource: "identifier bytes", Limit: 256}
	}
	for i := range len(name) {
		if !identifierContinue(name[i]) {
			return &UnsupportedError{Reason: "non-ASCII identifiers are not supported by Bazel"}
		}
	}
	return nil
}

// validateLiteral also completes the value of a string with hidden octal escapes.
func (e *interpreter) validateLiteral(x *syntax.Literal) error {
	if x.Token == syntax.BYTES {
		return &UnsupportedError{Reason: "byte literals are not supported by Bazel"}
	}
	if x.Token == syntax.STRING && !strings.HasPrefix(x.Raw, "r") {
		// Bazel permits octal and single-character escapes, but not hex
		// or Unicode escapes accepted by the upstream Go scanner.
		for i := 0; i+1 < len(x.Raw); i++ {
			if x.Raw[i] == '\\' {
				i++
				switch x.Raw[i] {
				case 'x', 'u', 'U':
					return &UnsupportedError{Reason: "hex and Unicode escapes are not supported by Bazel"}
				}
			}
		}
	}
	if value, ok := x.Value.(string); ok && e.hiddenOctal {
		shown, err := showOctalEscapes(value)
		if err != nil {
			return err
		}
		x.Value = shown
	}
	return nil
}

func (e *interpreter) validateIncludeCall(call *syntax.CallExpr, env *scope) error {
	invalid := &UnsupportedError{Reason: "include requires a literal string label and optional literal dev_dependency boolean"}
	if len(call.Args) < 1 || len(call.Args) > 2 {
		return invalid
	}
	label, ok := unparenExpr(call.Args[0]).(*syntax.Literal)
	if !ok || label.Token != syntax.STRING {
		return invalid
	}
	if len(call.Args) == 2 {
		if !e.allowIncludeDev {
			return &UnsupportedError{Reason: "include dev_dependency is not available for this Bazel version"}
		}
		named, ok := call.Args[1].(*syntax.BinaryExpr)
		if !ok || named.Op != syntax.EQ || named.X.(*syntax.Ident).Name != "dev_dependency" {
			return invalid
		}
		value, ok := unparenExpr(named.Y).(*syntax.Ident)
		if !ok || value.Name != "True" && value.Name != "False" {
			return invalid
		}
		// A global assignment of True/False shadows the predeclared value
		// throughout this file. Such a name is not a boolean literal.
		if _, assigned := env.values[value.Name]; assigned {
			return &UnsupportedError{Reason: "include dev_dependency uses a shadowed boolean name"}
		}
	}
	return nil
}

func (e *interpreter) validateCall(x *syntax.CallExpr, env *scope, depth int) error {
	if err := e.checkItems(len(x.Args)); err != nil {
		return atNode(x, err)
	}
	if x != e.directInclude {
		if err := e.validateExpr(x.Fn, env, depth); err != nil {
			return err
		}
	}
	seen := make(map[string]bool)
	seenExpand := false
	for _, arg := range x.Args {
		if seenExpand {
			return atNode(arg, fmt.Errorf("argument may not follow **kwargs"))
		}
		keyword := false
		switch a := arg.(type) {
		case *syntax.BinaryExpr:
			if a.Op == syntax.EQ {
				name := a.X.(*syntax.Ident).Name
				if err := checkIdentifier(name); err != nil {
					return atNode(a.X, err)
				}
				if seen[name] {
					return atNode(a, fmt.Errorf("duplicate keyword argument %q", name))
				}
				if err := e.chargeMemory(64 + len(name)); err != nil {
					return atNode(a, err)
				}
				seen[name], keyword = true, true
				arg = a.Y // The keyword name is not a variable reference.
			}
		case *syntax.UnaryExpr:
			switch a.Op {
			case syntax.STAR:
				return atNode(a, &UnsupportedError{Reason: "positional *args are not permitted"})
			case syntax.STARSTAR:
				if !e.allowKwargs {
					return atNode(a, &UnsupportedError{Reason: "**kwargs are not available for this Bazel version"})
				}
				dict, ok := unparenExpr(a.X).(*syntax.DictExpr)
				if !ok {
					return atNode(a, &UnsupportedError{Reason: "**kwargs must be a literal dictionary"})
				}
				arg, seenExpand, keyword = dict, true, true
			}
		}
		if !keyword && len(seen) != 0 {
			return atNode(arg, fmt.Errorf("positional argument after keyword argument"))
		}
		if err := e.validateExpr(arg, env, depth); err != nil {
			return err
		}
	}
	return nil
}

func (e *interpreter) exec(stmt syntax.Stmt, env *scope) error {
	if err := e.charge(1); err != nil {
		return atNode(stmt, err)
	}
	switch stmt := stmt.(type) {
	case *syntax.AssignStmt:
		value, err := e.eval(stmt.RHS, env)
		if err != nil {
			return err
		}
		return atNode(stmt, e.assign(stmt.LHS, value, env))
	case *syntax.ExprStmt:
		_, err := e.eval(stmt.X, env)
		return err
	default:
		return atNode(stmt, &UnsupportedError{Reason: "statement syntax is unsupported"})
	}
}

func (e *interpreter) assign(target syntax.Expr, value starlark.Value, env *scope) error {
	if err := e.charge(1); err != nil {
		return err
	}
	switch target := unparenExpr(target).(type) {
	case *syntax.Ident:
		env.values[target.Name] = value
		return nil
	case *syntax.TupleExpr:
		return e.unpack(target.List, value, env)
	case *syntax.ListExpr:
		return e.unpack(target.List, value, env)
	default:
		return &UnsupportedError{Reason: "invalid assignment target"}
	}
}

func (e *interpreter) unpack(targets []syntax.Expr, value starlark.Value, env *scope) error {
	if err := e.chargeValue(value); err != nil {
		return err
	}
	seq, _, err := e.knownIterable(value)
	if err != nil {
		return err
	}
	iter := seq.Iterate()
	defer iter.Done()
	var item starlark.Value
	for _, target := range targets {
		if !iter.Next(&item) {
			return fmt.Errorf("not enough values to unpack")
		}
		if err := e.assign(target, item, env); err != nil {
			return err
		}
	}
	if iter.Next(&item) {
		return fmt.Errorf("too many values to unpack")
	}
	return nil
}

func (e *interpreter) eval(x syntax.Expr, env *scope) (starlark.Value, error) {
	if x == nil {
		return nil, nil // absent slice operand
	}
	if err := e.charge(1); err != nil {
		return nil, atNode(x, err)
	}
	if e.exprDepth >= e.limits.MaxNesting {
		return nil, atNode(x, &LimitError{Resource: "expression nesting", Limit: e.limits.MaxNesting})
	}
	e.exprDepth++
	defer func() { e.exprDepth-- }()

	result, err := e.evalExpr(x, env)
	if err != nil {
		return nil, atNode(x, err)
	}
	if result == nil {
		return nil, atNode(x, &UnsupportedError{Reason: "expression returned no value"})
	}
	if err := e.chargeValue(result); err != nil {
		return nil, atNode(x, err)
	}
	return result, nil
}

func (e *interpreter) evalExpr(x syntax.Expr, env *scope) (starlark.Value, error) {
	switch x := x.(type) {
	case *syntax.Ident:
		value, ok, err := e.lookup(env, x.Name)
		if err != nil {
			return nil, err
		}
		if !ok || value == nil {
			return nil, fmt.Errorf("name %q referenced before assignment", x.Name)
		}
		return value, nil
	case *syntax.Literal:
		return evalLiteral(x)
	case *syntax.ParenExpr:
		return e.eval(x.X, env)
	case *syntax.UnaryExpr:
		value, err := e.eval(x.X, env)
		if err != nil {
			return nil, err
		}
		return e.unary(x.Op, value)
	case *syntax.BinaryExpr:
		return e.evalBinary(x, env)
	case *syntax.CondExpr:
		cond, err := e.eval(x.Cond, env)
		if err != nil {
			return nil, err
		}
		if cond.Truth() {
			return e.eval(x.True, env)
		}
		return e.eval(x.False, env)
	case *syntax.TupleExpr:
		return e.evalItems(x.List, env)
	case *syntax.ListExpr:
		items, err := e.evalItems(x.List, env)
		if err != nil {
			return nil, err
		}
		return starlark.NewList(items), nil
	case *syntax.DictExpr:
		return e.evalDict(x, env)
	case *syntax.DotExpr:
		value, err := e.eval(x.X, env)
		if err != nil {
			return nil, err
		}
		return e.attribute(value, x.Name.Name)
	case *syntax.IndexExpr:
		value, err := e.eval(x.X, env)
		if err != nil {
			return nil, err
		}
		key, err := e.eval(x.Y, env)
		if err != nil {
			return nil, err
		}
		return e.index(value, key)
	case *syntax.SliceExpr:
		return e.evalSlice(x, env)
	case *syntax.CallExpr:
		return e.evalCall(x, env)
	case *syntax.Comprehension:
		return e.evalComprehension(x, env)
	default:
		return nil, &UnsupportedError{Reason: "expression syntax is unsupported"}
	}
}

func evalLiteral(lit *syntax.Literal) (starlark.Value, error) {
	switch v := lit.Value.(type) {
	case int64:
		return starlark.MakeInt64(v), nil
	case *big.Int:
		return starlark.MakeBigInt(v), nil
	case float64:
		return starlark.Float(v), nil
	case string:
		if lit.Token == syntax.STRING {
			return starlark.String(v), nil
		}
	}
	return nil, &UnsupportedError{Reason: "literal type is unsupported"}
}

func (e *interpreter) evalBinary(x *syntax.BinaryExpr, env *scope) (starlark.Value, error) {
	left, err := e.eval(x.X, env)
	if err != nil {
		return nil, err
	}
	if x.Op == syntax.AND && !left.Truth() || x.Op == syntax.OR && left.Truth() {
		return left, nil
	}
	right, err := e.eval(x.Y, env)
	if err != nil {
		return nil, err
	}
	if x.Op == syntax.AND || x.Op == syntax.OR {
		return right, nil
	}
	return e.binary(x.Op, left, right)
}

func (e *interpreter) evalItems(exprs []syntax.Expr, env *scope) (starlark.Tuple, error) {
	if err := e.checkItems(len(exprs)); err != nil {
		return nil, err
	}
	if err := e.chargeMemory(64 + len(exprs)*16); err != nil {
		return nil, err
	}
	items := make(starlark.Tuple, len(exprs))
	for i, expr := range exprs {
		value, err := e.eval(expr, env)
		if err != nil {
			return nil, err
		}
		items[i] = value
	}
	return items, nil
}

func (e *interpreter) evalDict(x *syntax.DictExpr, env *scope) (starlark.Value, error) {
	if err := e.checkItems(len(x.List)); err != nil {
		return nil, err
	}
	if err := e.chargeMemory(128 + len(x.List)*128); err != nil {
		return nil, err
	}
	dict := starlark.NewDict(len(x.List))
	for _, entry := range x.List {
		key, value, err := e.evalEntry(entry.(*syntax.DictEntry), env)
		if err != nil {
			return nil, err
		}
		// Dictionary literals require unique keys. A comprehension may
		// overwrite keys, matching Starlark.
		if err := e.chargeHash(key, dict.Len()); err != nil {
			return nil, err
		}
		if _, found, err := dict.Get(key); err != nil {
			return nil, err
		} else if found {
			return nil, fmt.Errorf("duplicate key in dictionary literal")
		}
		if err := e.setDictKey(dict, key, value); err != nil {
			return nil, err
		}
	}
	return dict, nil
}

func (e *interpreter) evalEntry(entry *syntax.DictEntry, env *scope) (key, value starlark.Value, err error) {
	key, err = e.eval(entry.Key, env)
	if err != nil {
		return nil, nil, err
	}
	value, err = e.eval(entry.Value, env)
	return key, value, err
}

func (e *interpreter) evalSlice(x *syntax.SliceExpr, env *scope) (starlark.Value, error) {
	values := make([]starlark.Value, 4)
	for i, expr := range []syntax.Expr{x.X, x.Lo, x.Hi, x.Step} {
		value, err := e.eval(expr, env)
		if err != nil {
			return nil, err
		}
		values[i] = value
	}
	return e.slice(values[0], values[1], values[2], values[3])
}

func (e *interpreter) evalCall(x *syntax.CallExpr, env *scope) (starlark.Value, error) {
	fn, err := e.eval(x.Fn, env)
	if err != nil {
		return nil, err
	}
	var args starlark.Tuple
	var kwargs []starlark.Tuple
	seen := make(map[string]bool)
	emitKeyword := func(name string, value starlark.Value) error {
		if seen[name] {
			return fmt.Errorf("duplicate keyword argument %q", name)
		}
		if err := e.checkItems(len(args) + len(kwargs) + 1); err != nil {
			return err
		}
		if err := e.chargeMemory(128 + len(name)); err != nil {
			return err
		}
		seen[name] = true
		kwargs = append(kwargs, starlark.Tuple{starlark.String(name), value})
		return nil
	}
	for _, expr := range x.Args {
		if named, ok := expr.(*syntax.BinaryExpr); ok && named.Op == syntax.EQ {
			value, err := e.eval(named.Y, env)
			if err != nil {
				return nil, err
			}
			if err := emitKeyword(named.X.(*syntax.Ident).Name, value); err != nil {
				return nil, err
			}
			continue
		}
		if expand, ok := expr.(*syntax.UnaryExpr); ok && expand.Op == syntax.STARSTAR {
			value, err := e.eval(expand.X, env)
			if err != nil {
				return nil, err
			}
			dict := value.(*starlark.Dict) // verified literal by validateCall
			if err := e.chargeValue(dict); err != nil {
				return nil, err
			}
			for _, pair := range dict.Items() {
				name, ok := starlark.AsString(pair[0])
				if !ok {
					return nil, fmt.Errorf("**kwargs keys must be strings")
				}
				if err := emitKeyword(name, pair[1]); err != nil {
					return nil, err
				}
			}
			continue
		}
		if len(kwargs) != 0 {
			return nil, fmt.Errorf("positional argument after keyword argument")
		}
		value, err := e.eval(expr, env)
		if err != nil {
			return nil, err
		}
		if err := e.checkItems(len(args) + 1); err != nil {
			return nil, err
		}
		if err := e.chargeMemory(32); err != nil {
			return nil, err
		}
		args = append(args, value)
	}
	return e.call(x, fn, args, kwargs)
}

func (e *interpreter) evalComprehension(x *syntax.Comprehension, env *scope) (starlark.Value, error) {
	inner, err := e.declareComp(x, env)
	if err != nil {
		return nil, err
	}
	var items []starlark.Value
	var dict *starlark.Dict
	if x.Curly {
		if _, ok := x.Body.(*syntax.DictEntry); !ok {
			return nil, &UnsupportedError{Reason: "set comprehensions are unsupported"}
		}
		if err := e.chargeMemory(128); err != nil {
			return nil, err
		}
		dict = starlark.NewDict(0)
	}
	emit := func() error {
		if dict != nil {
			key, value, err := e.evalEntry(x.Body.(*syntax.DictEntry), inner)
			if err != nil {
				return err
			}
			return e.setDictKey(dict, key, value)
		}
		if err := e.checkItems(len(items) + 1); err != nil {
			return err
		}
		if err := e.chargeMemory(32); err != nil {
			return err
		}
		value, err := e.eval(x.Body, inner)
		if err != nil {
			return err
		}
		items = append(items, value)
		return nil
	}
	if err := e.walkClauses(x.Clauses, env, inner, emit); err != nil {
		return nil, err
	}
	if dict != nil {
		return dict, nil
	}
	return starlark.NewList(items), nil
}

func (e *interpreter) walkClauses(clauses []syntax.Node, env, inner *scope, emit func() error) error {
	if err := e.charge(1); err != nil {
		return err
	}
	if len(clauses) == 0 {
		return emit()
	}
	// Only the iterable of the first clause sees the surrounding scope.
	// All recursive calls pass the comprehension scope as env.
	switch clause := clauses[0].(type) {
	case *syntax.IfClause:
		cond, err := e.eval(clause.Cond, inner)
		if err != nil {
			return err
		}
		if cond.Truth() {
			return e.walkClauses(clauses[1:], inner, inner, emit)
		}
		return nil
	case *syntax.ForClause:
		iterable, err := e.eval(clause.X, env)
		if err != nil {
			return err
		}
		seq, _, err := e.knownIterable(iterable)
		if err != nil {
			return err
		}
		iter := seq.Iterate()
		defer iter.Done()
		var value starlark.Value
		for iter.Next(&value) {
			if err := e.charge(1); err != nil {
				return err
			}
			if err := e.assign(clause.Vars, value, inner); err != nil {
				return err
			}
			if err := e.walkClauses(clauses[1:], inner, inner, emit); err != nil {
				return err
			}
		}
		return nil
	default:
		return &UnsupportedError{Reason: "unsupported comprehension clause"}
	}
}
