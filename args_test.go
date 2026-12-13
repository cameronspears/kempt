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
			t.Errorf("kempt %s %v: got %q, want %q", c.cmd, c.args, got, c.want)
		}
	}
}

// TestOptionAsValue: `-m --push` is refused, not a commit message "--push" that also pushes.
func TestOptionAsValue(t *testing.T) {
	if got := checkArgs("team", []string{"--jobs", "2", "--", "agent", "one\ntwo"}); got != "use single-line worker arguments" {
		t.Errorf("missed a multiline argument before starting the team: %q", got)
	}
	if got := checkArgs("team", []string{"--jobs", "2", "--push", "--", "agent"}); got != "kempt team only lands locally. Remove --push" {
		t.Errorf("team push advice: %q", got)
	}
	if got := checkArgs("team", []string{"--jobs", "2", "--", "agent", "--push"}); got != "" {
		t.Errorf("rejected an argument for the worker program: %q", got)
	}
	if got := checkArgs("worker", []string{"--queue", "2s", "--land", "--repair", "--repair", "--", "agent"}); got != `unexpected option "--repair". Check the order and remove duplicates` {
		t.Errorf("duplicate option advice: %q", got)
	}
	for _, args := range [][]string{{"--jobs", "0", "--", "agent"}, {"--jobs", "2", "--push", "--", "agent"}, {"--jobs", "2", "--tests", "--"}, {"--jobs", "2", "--watchdog", "--repair", "--", "agent"}} {
		if checkArgs("team", args) == "" {
			t.Fatalf("accepted unsafe team options %q", args)
		}
	}
	if why := checkArgs("team", []string{"--jobs", "100", "--tests", "--repair", "--resume-edits", "--retry-clean", "--", "agent"}); why != "" {
		t.Fatal(why)
	}

	for _, args := range [][]string{{"--limit", "0", "--queue", "1s", "--land", "--", "agent"}, {"--limit", "1", "--queue", "1s", "--", "agent"}, {"--queue", "2s", "--resume-edits", "--", "agent"}, {"--queue", "2s", "--repair", "--", "agent"}, {"--land", "--", "agent"}, {"--queue", "2s", "--land", "--push", "--", "agent"}, {"--queue", "1s", "--land", "--land", "--", "agent"}} {
		if checkArgs("worker", args) == "" {
			t.Fatalf("accepted unsafe worker options %q", args)
		}
	}
	if got := checkArgs("worker", []string{"--limit", "1", "--queue", "2m", "--land", "--repair", "--retry-clean", "--watchdog", "1m", "--", "agent"}); got != "" {
		t.Fatal(got)
	}
	if got := checkArgs("land", []string{"--squash", "-m", "--push"}); got == "" {
		t.Error("land --squash -m --push: accepted")
	}
	if got := checkArgs("land", []string{"--squash", "-m", "fix the --push flag"}); got != "" {
		t.Errorf("a message mentioning an option: %q", got)
	}
	for _, extra := range []string{"--push", "--anyway", "--squash"} {
		if checkArgs("land", []string{"--defer", "--json", extra}) == "" {
			t.Errorf("accepted %s even though a retry cannot preserve it", extra)
		}
	}
}
