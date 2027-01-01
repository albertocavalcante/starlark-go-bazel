// Package starfile runs .bzl files the way Bazel does, including the step that
// gives a name to each rule, provider and aspect.
package starfile

import (
	"errors"
	"fmt"

	"go.starlark.net/resolve"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/albertocavalcante/starlark-go-bazel/types"
)

// exportable is a value that gets its name from the first global variable it is
// assigned to. Frozen reports whether its file has finished.
type exportable interface {
	starlark.Value
	Name() string
	SetName(string)
	Frozen() bool
}

// ExecSource parses and runs a .bzl file. See Exec.
func ExecSource(options *syntax.FileOptions, thread *starlark.Thread, path string, source []byte, predeclared starlark.StringDict) (starlark.StringDict, error) {
	file, err := options.Parse(path, source, 0)
	if err != nil {
		return nil, err
	}
	return Exec(thread, file, predeclared)
}

// Exec runs a parsed .bzl file, names the exportable values in its globals and
// freezes them. Like starlark.ExecFile, it returns the globals set so far when
// the file fails. It modifies file, and the thread can run only this file.
func Exec(thread *starlark.Thread, file *syntax.File, predeclared starlark.StringDict) (starlark.StringDict, error) {
	program, err := starlark.FileProgram(file, predeclared.Has)
	if err != nil {
		return nil, err
	}
	resolved, ok := file.Module.(*resolve.Module)
	if !ok {
		return nil, fmt.Errorf("%s: no resolved module", file.Path)
	}
	types.SetTargetRegistrar(thread, func(*types.RuleInstance) error {
		return errors.New("a rule can only be called while a BUILD file is evaluated")
	})
	globals, err := program.Init(thread, predeclared)
	exportErr := export(resolved, globals)
	globals.Freeze()
	if err == nil {
		err = exportErr
	}
	return globals, err
}

// export names values in the order of their first assignment, so that
// "first = rule(...)" followed by "second = first" gives the name "first".
// Values from loaded files are frozen and keep their names. It returns an error
// for the first name that a rule cannot have.
func export(file *resolve.Module, globals starlark.StringDict) error {
	var firstErr error
	for _, binding := range file.Globals {
		name := binding.First.Name
		value, ok := globals[name].(exportable)
		if ok && value.Name() == "" && !value.Frozen() {
			value.SetName(name)
			if rule, isRule := value.(*types.RuleClass); isRule && firstErr == nil {
				if err := rule.CheckName(); err != nil {
					firstErr = fmt.Errorf("%s: %w", binding.First.NamePos, err)
				}
			}
		}
	}
	return firstErr
}
