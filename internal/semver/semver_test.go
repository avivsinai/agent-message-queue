package semver

import "testing"

func TestCompare(t *testing.T) {
	for _, tc := range []struct {
		first, second string
		want          int
		ok            bool
	}{
		{"1.2.3", "v1.2.3", 0, true},
		{"v1.2.3-alpha", "v1.2.4+build", -1, true},
		{"v1.2", "v1.2.3", 0, false},
		{"dev", "v1.2.3", 0, false},
	} {
		got, ok := Compare(tc.first, tc.second)
		if got != tc.want || ok != tc.ok {
			t.Errorf("Compare(%q, %q) = (%d, %v), want (%d, %v)", tc.first, tc.second, got, ok, tc.want, tc.ok)
		}
	}
}

func TestNormalize(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{" 1.2.3 ", "v1.2.3"},
		{"v1.2.3", "v1.2.3"},
		{"dev", "dev"},
		{"1foo", "v1foo"},
		{"-1.2.3", "-1.2.3"},
		{"", ""},
	} {
		if got := Normalize(tc.raw); got != tc.want {
			t.Errorf("Normalize(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestParseAndCompareCore(t *testing.T) {
	parse := []struct {
		raw string
		ok  bool
	}{
		{"1.2.3", true},
		{"v1.2.3", true},
		{"1.2.3-rc.1+build.5", true},
		{"0.69.0-5-g7a7fbc6", true},
		{"01.2.3", false},
		{"1.02.3", false},
		{"1.2.03", false},
		{"1.2", false},
		{"1.2.3-", false},
		{"1.2.3-01", false},
		{"1.2.3+", false},
		{"", false},
		{"dev", false},
	}
	for _, test := range parse {
		if _, ok := Parse(test.raw); ok != test.ok {
			t.Errorf("Parse(%q) ok = %t, want %t", test.raw, ok, test.ok)
		}
	}
	compare := []struct {
		a, b string
		want int
	}{
		{"1.2.3", "1.2.4", -1},
		{"1.2.3", "1.2.3-rc.1", 0},
		{"10.0.0", "9.9.9", 1},
		{"v1.10.0", "1.9.0", 1},
	}
	for _, test := range compare {
		a, _ := Parse(test.a)
		b, _ := Parse(test.b)
		if got := CompareCore(a, b); got != test.want {
			t.Errorf("CompareCore(%q, %q) = %d, want %d", test.a, test.b, got, test.want)
		}
	}
}
