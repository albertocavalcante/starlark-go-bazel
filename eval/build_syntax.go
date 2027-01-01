package eval

import (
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
	program, err := starlark.FileProgram(file, predeclared.Has)
	if err != nil {
		return nil, err
	}
	globals, err := program.Init(thread, predeclared)
	globals.Freeze()
	return globals, err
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
