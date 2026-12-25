package jsonlist

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestEach(t *testing.T) {
	t.Parallel()
	type item struct {
		A string
		B []int
	}
	for list, c := range map[string]struct {
		want []string
		bad  bool
	}{
		``:     {},
		`null`: {},
		`[]`:   {},
		// Nothing of an item stays in the next one.
		` [{"a":"x","b":[1]}, {}, null, {"a":"y"}] `: {want: []string{"x1", "0", "0", "y0"}},
		`[{"a":"x"},{"a":5},{"a":"y"}]`:              {want: []string{"x0"}, bad: true},
		`[{"a":"stop"},5]`:                           {want: []string{"stop0"}},
		`{"a":"x"}`:                                  {bad: true},
		`"x"`:                                        {bad: true},
		`[{"a":"x"},`:                                {want: []string{"x0"}, bad: true},
	} {
		var got []string
		err := Each(json.RawMessage(list), func(i item) bool {
			got = append(got, i.A+string(rune('0'+len(i.B))))
			return i.A != "stop"
		})
		if !slices.Equal(got, c.want) || (err != nil) != c.bad {
			t.Errorf("%s: %q, %v; want %q, an error %v", list, got, err, c.want, c.bad)
		}
	}
}

func TestAtMost(t *testing.T) {
	t.Parallel()
	for list, want := range map[string]bool{
		``: true, `null`: true, `[]`: true, `[1,{}]`: true, `[1,{},null]`: false, `[[1,2,3],{"a":[1,2,3]}]`: true, `{"a":1}`: true,
	} {
		if got := AtMost(json.RawMessage(list), 2); got != want {
			t.Errorf("%s has at most 2 items: %v, want %v", list, got, want)
		}
	}
}
