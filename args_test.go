package main

import "testing"

// TestHelpWord: `help` asks for help only on its own; --help and -h anywhere.
func TestHelpWord(t *testing.T) {
	for _, c := range []struct {
		cmd  string
		args []string
		want string
	}{
		{"rename", []string{"help", "showHelp"}, ""},
		{"rename", []string{"help"}, "help"},
		{"commit", []string{"-m", "x", "help"}, ""},
		{"land", []string{"help"}, "help"},
		{"land", []string{"--help"}, "help"},
		{"rename", []string{"a", "b", "-h"}, "help"},
	} {
		if got := checkArgs(c.cmd, c.args); got != c.want {
			t.Errorf("weft %s %v: got %q, want %q", c.cmd, c.args, got, c.want)
		}
	}
}
