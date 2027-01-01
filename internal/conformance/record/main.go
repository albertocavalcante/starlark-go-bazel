// Command record loads the conformance cases with real Bazel and saves the
// results. With -check, it compares them with the saved results instead.
//
// It needs Bazelisk, as "bazelisk", and downloads each Bazel release.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/albertocavalcante/starlark-go-bazel/internal/conformance"
)

func main() {
	log.SetFlags(0)
	out := flag.String("out", "testdata/bazel.json", "file with the results")
	check := flag.Bool("check", false, "fail if Bazel's results differ from the saved ones")
	releases := flag.String("releases", strings.Join(conformance.Releases, ","), "Bazel releases, separated by commas")
	flag.Parse()
	// Stopping the command must still stop Bazel and delete its files.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, *out, *check, strings.Split(*releases, ","))
	stop()
	if err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, out string, check bool, releases []string) error {
	cases, err := conformance.Cases()
	if err != nil {
		return err
	}
	results := conformance.Results{}
	for _, release := range releases {
		if results[release], err = record(ctx, release, cases); err != nil {
			return fmt.Errorf("with Bazel %s: %w", release, err)
		}
		log.Printf("Bazel %s: %d cases", release, len(cases))
	}
	if check {
		return compare(results)
	}
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(results); err != nil {
		return err
	}
	return os.WriteFile(out, encoded.Bytes(), 0o600)
}

func compare(results conformance.Results) error {
	saved, err := conformance.Recorded()
	if err != nil {
		return err
	}
	same := true
	for release, byCase := range results {
		for name, result := range byCase {
			if !reflect.DeepEqual(result, saved[release][name]) {
				same = false
				log.Printf("Bazel %s, %s: got %+v, saved %+v", release, name, result, saved[release][name])
			}
		}
	}
	if !same {
		return errors.New("the saved results are out of date: run go generate ./internal/conformance")
	}
	return nil
}

// bazel is one release with a workspace.
type bazel struct{ release, workspace, outputRoot string }

// record loads every case with one Bazel release, in a temporary workspace.
func record(ctx context.Context, release string, cases []conformance.Case) (_ map[string]conformance.Result, err error) {
	temp, err := os.MkdirTemp("", "conformance")
	if err != nil {
		return nil, err
	}
	if temp, err = filepath.EvalSymlinks(temp); err != nil {
		return nil, err
	}
	b := bazel{release: release, workspace: filepath.Join(temp, "workspace"), outputRoot: filepath.Join(temp, "output")}
	defer func() {
		_, _, stopErr := b.command(context.WithoutCancel(ctx), "shutdown")
		err = errors.Join(err, stopErr, removeAll(temp))
	}()

	return b.loadAll(ctx, cases)
}

// loadAll writes the workspace and loads each case.
func (b bazel) loadAll(ctx context.Context, cases []conformance.Case) (map[string]conformance.Result, error) {
	err := write(filepath.Join(b.workspace, "MODULE.bazel"), "module(name = \"conformance\")\n")
	if err != nil {
		return nil, err
	}
	byCase := map[string]conformance.Result{}
	for _, c := range cases {
		for name, content := range c.Files {
			err = write(filepath.Join(b.workspace, c.Name, name), content)
			if err != nil {
				return nil, err
			}
		}
	}
	for _, c := range cases {
		if byCase[c.Name], err = b.load(ctx, c.Name); err != nil {
			return nil, fmt.Errorf("case %s: %w", c.Name, err)
		}
	}
	return byCase, nil
}

func write(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o600)
}

// removeAll deletes a Bazel output directory, which has read-only directories.
func removeAll(root string) error {
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			return os.Chmod(path, 0o700) //nolint:gosec // A directory needs the x bit.
		}
		return err
	})
	return errors.Join(err, os.RemoveAll(root))
}

func (b bazel) command(ctx context.Context, args ...string) (stdout, stderr string, err error) {
	startup := []string{"--ignore_all_rc_files", "--output_user_root=" + b.outputRoot, "--host_jvm_args=-Xmx1g"}
	command := exec.CommandContext(ctx, "bazelisk", append(startup, args...)...) //nolint:gosec // The arguments are our own.
	command.Dir = b.workspace
	command.Env = append(os.Environ(), "USE_BAZEL_VERSION="+b.release)
	var out, errOut bytes.Buffer
	command.Stdout, command.Stderr = &out, &errOut
	err = command.Run()
	return out.String(), errOut.String(), err
}

var (
	// otherRE matches Bazel's other messages. Any other line after a DEBUG line
	// belongs to the text of that print().
	otherRE = regexp.MustCompile(`^(?:ERROR|WARNING|INFO|Loading|Starting|Extracting|Computing|Analyzing)\b`)
	debugRE = regexp.MustCompile(`^DEBUG: \S+?:\d+:\d+: (.*)$`)
	errorRE = regexp.MustCompile(`^(?:ERROR: (?:\S+?:\d+:\d+: )?|Error(?: in \w+)?: )(.*)$`)
)

// loadingFailed is the exit code of "bazel query" when a package has an error.
const loadingFailed = 7

// traceback starts a call stack. The line with the error comes after it.
const traceback = "Traceback (most recent call last):"

// load loads one package and returns what it shows.
func (b bazel) load(ctx context.Context, name string) (conformance.Result, error) {
	stdout, stderr, err := b.command(ctx, "query", "--output=label_kind", "--color=no", "--curses=no",
		"--noshow_progress", "--lockfile_mode=off", "//"+name+":all")
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return conformance.Result{}, err
	}
	var result conformance.Result
	printing := false
	for line := range strings.Lines(stderr) {
		line = strings.TrimRight(line, "\n")
		if m := debugRE.FindStringSubmatch(line); m != nil {
			result.Prints = append(result.Prints, m[1])
			printing = true
			continue
		}
		if printing && !otherRE.MatchString(line) {
			result.Prints[len(result.Prints)-1] += "\n" + line
			continue
		}
		printing = false
		if m := errorRE.FindStringSubmatch(line); m != nil && (result.Error == "" || result.Error == traceback) {
			result.Error = strings.ReplaceAll(m[1], b.workspace+"/", "")
		}
	}
	// The error must be about loading this package, and not about the machine.
	if err != nil && (exit.ExitCode() != loadingFailed || !strings.Contains(stderr, "/"+name+"/")) || (err != nil) != (result.Error != "") {
		return conformance.Result{}, fmt.Errorf("unexpected reply from Bazel (%v):\n%s", err, stderr)
	}
	if err == nil {
		result.Targets = strings.Split(strings.TrimSpace(stdout), "\n")
		slices.Sort(result.Targets)
		if strings.TrimSpace(stdout) == "" {
			result.Targets = nil
		}
	}
	return result, nil
}
