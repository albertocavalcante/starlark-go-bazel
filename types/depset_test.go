package types_test

import (
	"testing"

	"go.starlark.net/starlark"

	"github.com/albertocavalcante/starlark-go-bazel/types"
)

// A value can only be an element once nothing can change it. Checking this must
// neither change the value nor mistake a loop over it for a frozen value.
func TestDepsetElementIsFrozen(t *testing.T) {
	filledDict := starlark.NewDict(1)
	if err := filledDict.SetKey(starlark.String("k"), starlark.MakeInt(1)); err != nil {
		t.Fatal(err)
	}
	filledSet := starlark.NewSet(1)
	if err := filledSet.Insert(starlark.MakeInt(1)); err != nil {
		t.Fatal(err)
	}
	for _, value := range []starlark.Iterable{
		starlark.NewList(nil),
		starlark.NewList([]starlark.Value{starlark.MakeInt(1)}),
		starlark.NewDict(0),
		filledDict,
		starlark.NewSet(0),
		filledSet,
	} {
		before := value.String()
		t.Run(value.Type()+" "+before, func(t *testing.T) {
			element := []starlark.Value{starlark.Tuple{value}}
			if _, err := types.NewDepset(types.OrderDefault, element, nil); err == nil {
				t.Error("a value that can change is accepted")
			}

			loop := value.Iterate()
			_, err := types.NewDepset(types.OrderDefault, element, nil)
			loop.Done()
			if err == nil {
				t.Error("a value that can change after the loop is accepted")
			}

			value.Freeze()
			if _, err := types.NewDepset(types.OrderDefault, element, nil); err != nil {
				t.Errorf("a frozen value is refused: %v", err)
			}
			if after := value.String(); after != before {
				t.Errorf("the value changed from %s to %s", before, after)
			}
		})
	}
}
