package eval

import (
	"errors"
	"fmt"
	"maps"
	"regexp"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

// execBuild runs a BUILD file, which allows less than a .bzl file.
func execBuild(thread *starlark.Thread, path string, source []byte, predeclared starlark.StringDict) (starlark.StringDict, error) {
	options := syntax.LegacyFileOptions()
	// Unlike in a .bzl file, a name can get a new value.
	options.GlobalReassign = true
	file, err := options.Parse(path, source, 0)
	if err != nil {
		return nil, err
	}
	err = checkBuildSyntax(file)
	if err != nil {
		return nil, err
	}

	// A name that the file sets has no other meaning in the file, also before
	// that line. With GlobalReassign, Starlark would use the built-in value
	// there. As a predeclared name without a value, it fails like in Bazel.
	own := namesSetBy(file)
	predeclared = maps.Clone(predeclared)
	for name := range own {
		delete(predeclared, name)
	}
	program, err := starlark.FileProgram(file, func(name string) bool {
		return own[name] || predeclared.Has(name)
	})
	if err != nil {
		return nil, err
	}
	globals, err := program.Init(thread, predeclared)
	globals.Freeze()

	var failed *starlark.EvalError
	if errors.As(err, &failed) {
		if m := noValueRE.FindStringSubmatch(failed.Msg); m != nil {
			failed.Msg = fmt.Sprintf("global variable %s referenced before assignment", m[1])
		}
	}
	return globals, err
}

// noValueRE matches the error for a predeclared name without a value.
var noValueRE = regexp.MustCompile(`^internal error: predeclared variable (\S+) is uninitialized$`)

// namesSetBy returns the names that a BUILD file loads or assigns. It can only
// do so at the top level.
func namesSetBy(file *syntax.File) map[string]bool {
	names := map[string]bool{}
	for _, stmt := range file.Stmts {
		switch stmt := stmt.(type) {
		case *syntax.LoadStmt:
			for _, name := range stmt.To {
				names[name.Name] = true
			}
		case *syntax.AssignStmt:
			addTargets(names, stmt.LHS)
		}
	}
	return names
}

// addTargets adds the names in the left side of an assignment.
func addTargets(names map[string]bool, target syntax.Expr) {
	switch target := target.(type) {
	case *syntax.Ident:
		names[target.Name] = true
	case *syntax.ParenExpr:
		addTargets(names, target.X)
	case *syntax.TupleExpr:
		for _, element := range target.List {
			addTargets(names, element)
		}
	case *syntax.ListExpr:
		for _, element := range target.List {
			addTargets(names, element)
		}
	}
}

// checkBuildSyntax returns an error for the first thing that Bazel does not
// allow in BUILD files. The error is a syntax.Error.
//
// Reference: DotBazelFileSyntaxChecker.java
func checkBuildSyntax(file *syntax.File) error {
	var found error
	syntax.Walk(file, func(node syntax.Node) bool {
		if found != nil || node == nil {
			return false
		}
		if bad, message := notInBuildFiles(node); bad != nil {
			start, _ := bad.Span()
			found = syntax.Error{Pos: start, Msg: message}
		}
		return found == nil
	})
	return found
}

// notInBuildFiles returns the part of a node that is not allowed, and why.
func notInBuildFiles(node syntax.Node) (bad syntax.Node, message string) {
	switch node := node.(type) {
	case *syntax.DefStmt, *syntax.LambdaExpr:
		return node, "functions may not be defined in BUILD files. You may move the function to a .bzl file and load it."
	case *syntax.ForStmt:
		return node, "`for` statements are not allowed in BUILD files. You may inline the loop, move it to a function definition (in a .bzl file), or as a last resort, use a list comprehension."
	case *syntax.IfStmt:
		return node, "`if` statements are not allowed in BUILD files. You may move conditional logic to a function definition (in a .bzl file), or for simple cases, use an if expression."
	case *syntax.CallExpr:
		for _, arg := range node.Args {
			if star, ok := arg.(*syntax.UnaryExpr); ok && (star.Op == syntax.STAR || star.Op == syntax.STARSTAR) {
				return star, star.Op.String() + " arguments are not allowed in BUILD files. Pass the arguments in explicitly."
			}
		}
	}
	return nil, ""
}
