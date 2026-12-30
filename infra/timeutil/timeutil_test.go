package timeutil

import "testing"

func TestParseDurationAndParseTime(t *testing.T) {
	valid := []struct {
		in   string
		want int
	}{
		{"0s", 0},
		{"30s", 30},
		{"5m", 300},
		{"2h", 7200},
		{"1d", 86400},
		{" 1d2h3m4s ", 86400 + 7200 + 180 + 4},
		{"10m30s", 630},
	}
	for _, tc := range valid {
		got, err := ParseDuration(tc.in)
		if err != nil {
			t.Fatalf("ParseDuration(%q) unexpected err: %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("ParseDuration(%q) = %d, want %d", tc.in, got, tc.want)
		}
		if got2 := ParseTime(tc.in); got2 != tc.want {
			t.Fatalf("ParseTime(%q) = %d, want %d", tc.in, got2, tc.want)
		}
	}

	invalid := []string{
		"",
		"   ",
		"10",
		"10ms",
		"-5s",
		"1s2m",
		"abc",
		"99999999999999999999d",
	}
	for _, in := range invalid {
		if _, err := ParseDuration(in); err == nil {
			t.Fatalf("ParseDuration(%q) expected error, got nil", in)
		}
		if got := ParseTime(in); got != 0 {
			t.Fatalf("ParseTime(%q) = %d, want 0", in, got)
		}
	}
}
