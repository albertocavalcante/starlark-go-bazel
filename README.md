# starlark-go-bazel

[![CI](https://github.com/albertocavalcante/starlark-go-bazel/actions/workflows/ci.yml/badge.svg)](https://github.com/albertocavalcante/starlark-go-bazel/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/albertocavalcante/starlark-go-bazel.svg)](https://pkg.go.dev/github.com/albertocavalcante/starlark-go-bazel)
[![Go Report Card](https://goreportcard.com/badge/github.com/albertocavalcante/starlark-go-bazel)](https://goreportcard.com/report/github.com/albertocavalcante/starlark-go-bazel)
[![License](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

A Go implementation of Bazel's Starlark dialect. Execute `.bzl` and `BUILD` files with full Bazel builtins, compile to WASM for browser-based tools, and evaluate rules without requiring actual build execution.

## Features

- **Full Bazel Builtins** — `rule()`, `provider()`, `aspect()`, `select()`, `depset()`, `struct()`
- **Attribute Module** — Complete `attr.*` support (string, int, bool, label, label_list, etc.)
- **Native Module** — `native.glob()`, `native.existing_rule()`, `native.package_name()`
- **Rule Context** — Full `ctx` object with `ctx.actions`, `ctx.attr`, `ctx.files`
- **Built-in Providers** — `DefaultInfo`, `OutputGroupInfo`, `Runfiles`
- **WASM Support** — Compile to WebAssembly for browser-based educational tools
- **Introspection** — Analyze rules, providers, and targets programmatically
- **Bounded module evaluation** — Record computed MODULE.bazel declarations for dependency resolution

## Installation

```bash
go get github.com/albertocavalcante/starlark-go-bazel
```

Requires Go 1.24+.

## Quick Start

```go
package main

import (
    "fmt"
    "log"

    "github.com/albertocavalcante/starlark-go-bazel/bzl"
)

func main() {
    interp := bzl.New(bzl.Options{})

    result, err := interp.Eval("rules.bzl", []byte(`
my_provider = provider(fields = ["x", "y"])

def _impl(ctx):
    out = ctx.actions.declare_file(ctx.label.name + ".txt")
    ctx.actions.write(out, "hello")
    return [DefaultInfo(files = depset([out]))]

my_rule = rule(
    implementation = _impl,
    attrs = {"srcs": attr.label_list()},
)
    `))
    if err != nil {
        log.Fatal(err)
    }

    fmt.Println("Exported symbols:", result.Globals.Keys())
}
```

## Evaluating MODULE.bazel

The [modulefile](modulefile/) package evaluates a bounded, expression-only
subset of Bazel 7–9 module files. It is useful for dependency resolvers that
encounter computed versions and comprehensions.

```go
result, err := modulefile.Evaluate(context.Background(), "MODULE.bazel", []byte(`
module(name = "example")
version = ".".join(["1", "7", "1"])
bazel_dep(name = "bazel_skylib", version = version)
`), modulefile.Options{BazelVersion: "9.4.0"})
if err != nil {
    return err
}
for _, call := range result.Calls {
    fmt.Println(call.Function, call.Position, call.Arguments)
}
```

Import `github.com/albertocavalcante/starlark-go-bazel/modulefile` alongside
`context` and `fmt`. For [go-bzlmod](https://github.com/albertocavalcante/go-bzlmod),
use the `modulefile.EvaluateModule` adapter with its optional evaluator hook.

### Evaluation contract

| Supported | Explicit limits |
| --- | --- |
| Assignments, expressions, comprehensions, selected safe built-ins and collection methods | Configurable source, nesting, work, collection, integer and allocation ceilings |
| Module declarations, dependencies and overrides | Source positions and immutable argument snapshots |
| Extension tags and repository declarations | Recorded symbolically, without fetching or executing extension or repository code |
| Literal includes for supported Bazel releases | Explicit caller-provided reader, shared budget, bounded count and depth |

Functions, statement-level control flow, arbitrary callables, `load()`, and
operations outside the bounded allowlist fail explicitly. Some string and
collection edge cases differ from native Bazel. The evaluator is designed for
module selection during discovery. It does not provide full Bazel interpreter
or extension semantics. File reads performed by an include reader must be
confined by the caller. A `LimitError` identifies a budget rejection, and an
`UnsupportedError` identifies an unsupported operation. Both result in a
failed evaluation with no returned declarations.

The default ceilings are 256 KiB total input, 200 levels of nesting, 1,000
operators per logical statement, 1,000,000 work units, 10,000 items per
collection, 4,096 integer bits, and 32 MiB of charged value allocation
estimates. Lower positive settings tighten the limits. Budget estimates are
deterministic and are not process RSS measurements.

The [pinned BCR fixtures](modulefile/testdata/) cover the computed protobuf
version in rules_kotlin and the nodep comprehensions in boost.pin_version.
Run the focused suite and benchmarks using

```sh
go test ./modulefile
go test ./modulefile -run '^$' -bench . -benchmem
```

## Package Structure

| Package | Description |
|---------|-------------|
| [`bzl`](bzl/) | Main interpreter entry point |
| [`modulefile`](modulefile/) | Bounded MODULE.bazel expression evaluation |
| [`types`](types/) | Core types: Label, Provider, Depset, RuleClass, File |
| [`attr`](attr/) | Attribute module (`attr.string()`, `attr.label()`, etc.) |
| [`builtins`](builtins/) | Built-in functions: `rule()`, `provider()`, `aspect()` |
| [`native`](native/) | Native module: `glob()`, `existing_rule()` |
| [`ctx`](ctx/) | Rule context object |
| [`providers`](providers/) | DefaultInfo, OutputGroupInfo, Runfiles |
| [`eval`](eval/) | Evaluation engine for .bzl and BUILD files |
| [`loader`](loader/) | Module loading with caching and cycle detection |
| [`semantics`](semantics/) | Bazel's Starlark language flags and their defaults, for each release from 7.0.0 to 9.4.0. Evaluation does not use them yet |
| [`analysis`](analysis/) | Introspection and pretty-printing utilities |
| [`wasm`](wasm/) | WebAssembly/JavaScript bindings |

## WASM Usage

Build for WebAssembly:

```bash
GOOS=js GOARCH=wasm go build -o main.wasm ./wasm/
```

Use in JavaScript:

```javascript
const go = new Go();
WebAssembly.instantiateStreaming(fetch("main.wasm"), go.importObject).then((result) => {
    go.run(result.instance);

    const interp = goBzl.createInterpreter();
    goBzl.addFile(interp, "rules.bzl", `
        my_rule = rule(implementation = lambda ctx: [], attrs = {})
    `);

    const result = goBzl.evalFile(interp, "rules.bzl");
    console.log(goBzl.introspect(interp, "my_rule"));
});
```

## Supported Builtins

### Core Functions

| Function | Description |
|----------|-------------|
| `rule()` | Define a rule with implementation and attributes |
| `provider()` | Define a provider schema |
| `aspect()` | Define an aspect |
| `select()` | Configurable attribute values |
| `depset()` | Create efficient nested sets |
| `struct()` | Create immutable structs |
| `Label()` | Parse label strings |

### Attribute Types

| Function | Description |
|----------|-------------|
| `attr.string()` | String attribute |
| `attr.int()` | Integer attribute |
| `attr.bool()` | Boolean attribute |
| `attr.label()` | Single label dependency |
| `attr.label_list()` | List of label dependencies |
| `attr.string_list()` | List of strings |
| `attr.string_dict()` | String to string dictionary |
| `attr.output()` | Declared output file |
| `attr.output_list()` | List of declared outputs |

### Native Functions

| Function | Description |
|----------|-------------|
| `native.glob()` | File pattern matching |
| `native.existing_rule()` | Get rule by name |
| `native.existing_rules()` | Get all rules in package |
| `native.package_name()` | Current package path |
| `native.repository_name()` | Current repository name |

## Dependencies

- [`go.starlark.net`](https://pkg.go.dev/go.starlark.net) — Base Starlark interpreter (pure Go, WASM-compatible)

## Known limitations

For analysis-mode (`bzl.Options.Mode = ModeAnalysis`, M5+):

- **`Hash(Permissive)` aborts the fork.** `stub.Permissive` values
  are intentionally unhashable so a `dict[Permissive]` lookup raises
  rather than collapsing every Permissive into one collision bucket.
  When this fires, the surrounding `(os, arch)` fork is recorded in
  `eval.InvokeResult.ForkErrors`; other forks continue. See plan 01
  §06 Q5 for the trade-off discussion (`docs/plans/01-bazel-builtins-emulation/06-risks-open-questions-and-milestones.md`).
- **`Permissive.Truth()` is always True.** Ruleset code that branches
  on `if not value:` will take the truthy branch even when the value
  was loaded-but-unset. Plan 01 §06 calls this out as "adjust on
  real-corpus evidence."
- **`taint.Marker` is a printable substring sentinel** (`"<permissive>"`).
  Detection is `strings.Contains(s, Marker)`. Pathological inputs
  that legitimately contain the marker text trigger a false positive
  (URLs are tainted when they aren't). Use `taint.Has(s)` as the
  supported entry point rather than direct substring comparisons.

## License

MIT — see [LICENSE](LICENSE) for details.
