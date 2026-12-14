package publisher

import "testing"

func TestFirefoxVersionComparison(t *testing.T) {
	for _, tt := range []struct {
		a, b string
		want int
	}{
		{"1.9", "1.10", -1},
		{"9", "10", -1},
		{"2.3.10.0", "2.3.9.999999999", 1},
		{"1", "1.0.0.0", 0},
		{"1.2", "1.2.0", 0},
		{"1.2.0.1", "1.2", 1},
		{"0.0.0.0", "0", 0},
		{"0.100000", "0.99999", 1},
		{"999999999", "999999998.999999999", 1},
	} {
		t.Run(tt.a+"/"+tt.b, func(t *testing.T) {
			a, aErr := parseVersion(tt.a)
			b, bErr := parseVersion(tt.b)
			if got := compareVersion(a, b); aErr != nil || bErr != nil || got != tt.want || compareVersion(b, a) != -tt.want {
				t.Fatalf("compareVersion = %d, want %d (errors %v, %v)", got, tt.want, aErr, bErr)
			}
		})
	}
	for _, invalid := range []string{"01", "1..0", "1.0.0.0.0", "1.0-rc", "1000000000", "v1", "+1", ""} {
		if _, err := parseVersion(invalid); err == nil {
			t.Errorf("invalid version accepted: %q", invalid)
		}
	}
}
