package semantics

import (
	"slices"
	"strings"
	"testing"
)

func mustNew(t *testing.T, release string, args ...string) *Semantics {
	t.Helper()
	s, err := New(release, args...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestDefaultsFollowTheRelease(t *testing.T) {
	const absent = "absent"
	for _, test := range []struct{ release, flag, want string }{
		{"7.7.3", "incompatible_disallow_empty_glob", "false"},
		{"8.0.0", "incompatible_disallow_empty_glob", "true"},
		{"8.9.0", "enable_workspace", "false"},
		{"9.0.0", "enable_workspace", absent},
		{"8.3.1", "experimental_cc_static_library", "false"},
		{"8.4.0", "experimental_cc_static_library", absent},
		{"9.4.0", "nested_set_depth_limit", "3500"},
	} {
		got := absent
		if flag, ok := mustNew(t, test.release).Flag(test.flag); ok {
			got = flag.Value
		}
		if got != test.want {
			t.Errorf("Bazel %s, %s = %s, want %s", test.release, test.flag, got, test.want)
		}
	}
}

func TestArguments(t *testing.T) {
	const (
		glob     = "incompatible_disallow_empty_glob"
		utf8     = "incompatible_enforce_starlark_utf8"
		steps    = "max_computation_steps"
		autoload = "incompatible_autoload_externally"
		override = "experimental_builtins_injection_override"
	)
	for _, test := range []struct {
		args       string
		flag, want string
	}{
		{"--" + glob, glob, "true"},
		{"--no" + glob, glob, "false"},
		{"--" + glob + "=0", glob, "false"},
		{"--" + glob + "=YES", glob, "true"},
		{"--" + glob + " --no" + glob, glob, "false"},
		{"--" + utf8 + "=Error", utf8, "error"},
		{"--" + utf8 + "=false", utf8, "off"},
		{"--" + utf8, utf8, "error"},
		{"--no" + utf8, utf8, "off"},
		{"--" + steps + "=500", steps, "500"},
		{"--" + autoload + "=x --" + autoload + "=c,b,a,a", autoload, "a,b,c"},
		{"--" + override + "=+a,-b --" + override + "=+c", override, "+a,-b,+c"},
		{"--noexperimental_allow_tags_propagation", "incompatible_allow_tags_propagation", "false"},
	} {
		flag, ok := mustNew(t, "8.4.1", strings.Fields(test.args)...).Flag(test.flag)
		if !ok || flag.Value != test.want {
			t.Errorf("%s: %s = %q, want %q", test.args, test.flag, flag.Value, test.want)
		}
	}
}

func TestRefusedInput(t *testing.T) {
	for _, test := range []struct{ release, arg, want string }{
		{"8.4.9", "", `no data for Bazel "8.4.9"`},
		{"8", "", `no data for Bazel "8"`},
		{"9.4.0", "--enable_workspace", "it exists in 7.1.0 to 8.9.0"},
		{"9.4.0", "--noenable_workspace", "it exists in 7.1.0 to 8.9.0"},
		{"9.4.0", "--incompatible_nothing", "no language flag --incompatible_nothing"},
		{"9.4.0", "incompatible_disallow_empty_glob", "must start with --"},
		{"9.4.0", "--noincompatible_disallow_empty_glob=1", "takes no value"},
		{"9.4.0", "--incompatible_disallow_empty_glob=maybe", "not a boolean"},
		{"9.4.0", "--max_computation_steps", "needs a value"},
		{"9.4.0", "--nomax_computation_steps", "only a boolean flag can start with --no"},
		{"9.4.0", "--experimental_enable_bzlmod", "it exists in 7.0.0 to 8.9.0"},
		{"9.4.0", "--incompatible_enforce_starlark_utf8=warnİng", "not off, warning or error"},
		{"9.4.0", "--nested_set_depth_limit=3000000000", "not a plain decimal number of 32 bits"},
		{"9.4.0", "--max_computation_steps=010", "not a plain decimal number"},
		{"9.4.0", "--incompatible_enforce_starlark_utf8=loud", "not off, warning or error"},
		{"9.4.0", "--experimental_builtins_injection_override=+a,,+b", "empty item"},
	} {
		var args []string
		if test.arg != "" {
			args = []string{test.arg}
		}
		if _, err := New(test.release, args...); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("New(%q, %q) error = %v, want %q", test.release, test.arg, err, test.want)
		}
	}
}

// Every default must be a value that the flag accepts, in its normal form.
func TestTableIsConsistent(t *testing.T) {
	for _, release := range Releases() {
		flags := mustNew(t, release).Flags()
		if len(flags) < 40 {
			t.Errorf("Bazel %s has only %d flags", release, len(flags))
		}
		for _, flag := range flags {
			h := find(flag.Name, slices.Index(releases, release))
			if got, err := h.parse(flag.Default); err != nil || got != flag.Default {
				t.Errorf("Bazel %s, %s: default %q reads as %q, %v", release, flag.Name, flag.Default, got, err)
			}
		}
	}
}

func TestTypedValues(t *testing.T) {
	s := mustNew(t, "9.4.0", "--max_computation_steps=500", "--experimental_builtins_injection_override=+a,-b")
	if f, _ := s.Flag("max_computation_steps"); f.Int() != 500 || f.Bool() || f.List() != nil {
		t.Errorf("steps = %+v", f)
	}
	if f, _ := s.Flag("experimental_builtins_injection_override"); !slices.Equal(f.List(), []string{"+a", "-b"}) {
		t.Errorf("list = %q", f.List())
	}
	if f, _ := s.Flag("incompatible_disallow_empty_glob"); !f.Bool() || f.List() != nil {
		t.Errorf("glob = %+v", f)
	}
}
