package reconciler

import "testing"

func TestDrifted(t *testing.T) {
	before := `{"A": 1, "List": [{"x": "a", "y": [1, 2]}, "b"], "Arn": "one"}`
	for now, want := range map[string]bool{
		before: false,
		`{"A": 1, "List": ["b", {"y": [2, 1], "x": "a"}], "Arn": "one"}`: false, // only the order
		`{"A": 1, "List": [{"x": "a", "y": [1, 2]}, "b"], "Arn": "two"}`: false, // not a setting
		`{"A": 2, "List": [{"x": "a", "y": [1, 2]}, "b"], "Arn": "one"}`: true,
		`{"A": 1, "List": [{"x": "a", "y": [1, 3]}, "b"], "Arn": "one"}`: true,
		`{"A": 1, "List": [{"x": "a", "y": [1, 2]}], "Arn": "one"}`:      true,
		`{"List": [{"x": "a", "y": [1, 2]}, "b"], "Arn": "one"}`:         true,
		`{"A": "1", "List": [{"x": "a", "y": [1, 2]}, "b"]}`:             true, // a text isn't a number
	} {
		if got := drifted([]string{"A", "List", "NeverShown"}, []byte(before), []byte(now)); got != want {
			t.Errorf("%s: %v, want %v", now, got, want)
		}
	}
}
