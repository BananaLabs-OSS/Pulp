package run

import "testing"

func TestApplicationInitParallelism(t *testing.T) {
	for _, tc := range []struct {
		input   string
		want    int
		invalid bool
	}{
		{"", 0, false}, {"0", 0, false}, {"1", 1, false}, {"4", 4, false},
		{"-1", 0, true}, {"invalid", 0, true}, {"1.5", 0, true},
	} {
		t.Run(tc.input, func(t *testing.T) {
			got, err := applicationInitParallelism(tc.input)
			if (err != nil) != tc.invalid || got != tc.want {
				t.Fatalf("parallelism(%q) = %d, %v", tc.input, got, err)
			}
		})
	}
}
