package types

import "testing"

func TestATestRuleIsExecutable(t *testing.T) {
	for _, tt := range []struct {
		name string
		opts []RuleClassOption
		want bool
	}{
		{"plain rule", nil, false},
		{"executable rule", []RuleClassOption{WithExecutable(true)}, true},
		{"test rule", []RuleClassOption{WithTest(true)}, true},
		{"test rule that says it is not executable", []RuleClassOption{WithTest(true), WithExecutable(false)}, true},
		{"analysis test rule", []RuleClassOption{WithAnalysisTest(true)}, true},
		{"rule with a test rule as its parent", []RuleClassOption{WithParent(NewRuleClass("mug_test", nil, map[string]*AttrDescriptor{}, WithTest(true)))}, true},
	} {
		if got := NewRuleClass("cup", nil, map[string]*AttrDescriptor{}, tt.opts...).IsExecutable(); got != tt.want {
			t.Errorf("%s: IsExecutable() = %t, want %t", tt.name, got, tt.want)
		}
	}
}
