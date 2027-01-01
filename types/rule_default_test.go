package types

import (
	"testing"

	"go.starlark.net/starlark"
)

func TestTheDefaultStaysWithItsOwner(t *testing.T) {
	words := starlark.NewList([]starlark.Value{starlark.String("z")})
	cup := NewRuleClass("cup", nil, map[string]*AttrDescriptor{
		"name":  {Type: AttrTypeString},
		"words": {Type: AttrTypeStringList, Default: words},
	})
	cup.SetName("cup")
	target, err := starlark.Call(&starlark.Thread{}, cup, nil, []starlark.Tuple{{starlark.String("name"), starlark.String("a")}})
	if err != nil {
		t.Fatal(err)
	}
	if err := words.Append(starlark.String("y")); err != nil {
		t.Errorf("the rule froze the list of its caller: %v", err)
	}
	value, err := target.(*RuleInstance).Attr("words")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := value.String(), `["z"]`; got != want {
		t.Errorf("words = %s, want %s", got, want)
	}
	if err := value.(*starlark.List).Append(starlark.None); err == nil {
		t.Error("the value of a target can change")
	}
}
