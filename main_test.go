package main

import "testing"

func TestWantsHelp(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"-h"}, true},
		{[]string{"--help"}, true},
		{[]string{"help"}, true},
		{[]string{"up", "--help"}, true},
		{[]string{"run", "-h"}, true},
		{[]string{"up", "ch"}, false},
		{[]string{"run", "--", "curl", "--help"}, false},
		{[]string{"run", "curl", "-h"}, false},
	} {
		if got := wantsHelp(tc.args); got != tc.want {
			t.Errorf("%v: %v", tc.args, got)
		}
	}
}
