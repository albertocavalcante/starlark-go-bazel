package eval

import (
	"strings"
	"testing"
)

func TestAttrArguments(t *testing.T) {
	for call, want := range map[string]string{
		`attr.string(default = "a", values = ["a"], mandatory = False, doc = "", configurable = False)`: "",
		`attr.int_list(allow_empty = False)`:                     "",
		`attr.label(cfg = "exec", executable = True)`:            "",
		`attr.label_list(providers = [], aspects = [])`:          "",
		`attr.label_keyed_string_dict(allow_files = True)`:       "",
		`attr.output_list(allow_empty = True, mandatory = True)`: "",
		`attr.string(manditory = True)`:                          `attr.string: unexpected keyword argument "manditory"`,
		`attr.bool(values = [True])`:                             `attr.bool: unexpected keyword argument "values"`,
		`attr.string_list(allow_files = True)`:                   `attr.string_list: unexpected keyword argument "allow_files"`,
		`attr.label_list(allow_single_file = True)`:              `attr.label_list: unexpected keyword argument "allow_single_file"`,
		`attr.output(default = "a")`:                             `attr.output: unexpected keyword argument "default"`,
		`attr.string(mandatory = 1)`:                             `attr.string: parameter "mandatory": expected bool, got int`,
		`attr.string_list(allow_empty = None)`:                   `attr.string_list: parameter "allow_empty": expected bool, got NoneType`,
	} {
		_, err := New(Options{}).EvalBzl("defs.bzl", []byte("x = "+call))
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: %v", call, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: got error %v, want %s", call, err, want)
		}
	}
}
