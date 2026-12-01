package main

import (
	"testing"
	"time"
)

func TestIdleReleaseAfterDefaultsToTwoMinutesAndZeroDisables(t *testing.T) {
	cases := []struct {
		value   string
		want    time.Duration
		wantErr bool
	}{
		{"", 2 * time.Minute, false},
		{"90s", 90 * time.Second, false},
		{"0", 0, false},
		{"5s", 0, true},
		{"soon", 0, true},
		{"-1m", 0, true},
		{"25h", 0, true},
	}
	for _, c := range cases {
		got, err := idleReleaseAfter(c.value)
		if (err != nil) != c.wantErr || (err == nil && got != c.want) {
			t.Errorf("idleReleaseAfter(%q) = %s, %v; want %s, error %v", c.value, got, err, c.want, c.wantErr)
		}
	}
}
