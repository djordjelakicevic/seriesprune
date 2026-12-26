package promql

import "testing"

func TestShape(t *testing.T) {
	tests := []struct {
		name             string
		dashboard, asRun string
		same             bool
	}{
		{"values and ranges", `rate(x{job="$job"}[$__rate_interval])`, `rate(x{job="api"}[1m0s])`, true},
		{"several values", `sum(x{pod=~"$pod",ns="a"})`, `sum(x{pod=~"(a|b)",ns="b"})`, true},
		{"layout", "sum by (a) (\n  x\n)", `sum by(a)(x)`, true},
		{"numbers", `topk($n, x) > $limit`, `topk(5, x) > 0.5`, true},
		{"offset and subquery", `max_over_time(x[$__range:$step] offset $o)`, `max_over_time(x[6h:1m] offset 1d)`, true},

		{"other metric", `sum(x)`, `sum(y)`, false},
		{"other name pattern", `sum({__name__=~"x.*"})`, `sum({__name__=~"y.*"})`, false},
		{"other label", `sum(x{a="1"})`, `sum(x{b="1"})`, false},
		{"other matcher type", `sum(x{a="1"})`, `sum(x{a!="1"})`, false},
		{"other grouping", `sum by (a) (x)`, `sum by (b) (x)`, false},
		{"unknown grouping", `sum by ($g) (x)`, `sum by (a) (x)`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, err := Shape(tt.dashboard)
			if err != nil {
				t.Fatal(err)
			}
			b, err := Shape(tt.asRun)
			if err != nil {
				t.Fatal(err)
			}
			if (a == b) != tt.same {
				t.Errorf("shapes %s and %s, want same = %v", a, b, tt.same)
			}
		})
	}
	if _, err := Shape("sum("); err == nil {
		t.Error("a broken query has a shape")
	}
}
