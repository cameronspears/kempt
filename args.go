package main

// What each command accepts, checked before anything runs. An agent that typed `kempt land --help`
// to read about landing once had its work landed instead (5 times in real sessions, 1-3 Dec 2026):
// commands only looked for the flags they knew and ignored the rest.

import (
	"strconv"
	"strings"
	"time"
)

type argSpec struct {
	flags  []string // on/off flags
	values []string // flags followed by a value
	words  int      // how many plain words it takes: 0, n, or -1 for any number
}

var argSpecs = map[string]argSpec{
	"install":  {flags: []string{"--git-only"}},
	"off":      {},
	"version":  {},
	"rollback": {},
	"notes":    {},
	"report":   {flags: []string{"--all", "--json"}, values: []string{"--days"}},
	"diary":    {flags: []string{"--all", "--json"}, values: []string{"--days"}},
	"setup":    {},
	"status":   {},
	"plan":     {flags: []string{"--done", "--verify", "--next", "--worker", "--suggest", "--draft", "--calls", "--tests", "--scope", "--extend"}, values: []string{"--provides", "--needs", "--wait", "--id", "--after", "--passes"}, words: -1},
	"sync":     {flags: []string{"--squash"}, values: []string{"-m"}},
	"commit":   {values: []string{"-m"}, words: -1},
	"land":     {flags: []string{"--push", "--squash", "--anyway", "--json", "--defer"}, values: []string{"-m", "--replaces"}},
	"batch":    {flags: []string{"--json", "--stdin"}, values: []string{"--repair"}, words: -1},
	"rename":   {flags: []string{"--dry-run", "--no-check"}, values: []string{"--in", "--file"}, words: 2},
}

// checkArgs: "" if cmd can run with these arguments; "help" if help was asked for; otherwise what
// is wrong, in words. Commands kempt runs itself (hook, merge-driver, debug) aren't listed.
func checkArgs(cmd string, args []string) string {
	if cmd == "team" {
		_, _, _, why := teamArgs(args)
		return why
	}
	if cmd == "worker" {
		if len(args) == 1 && (args[0] == "help" || args[0] == "--help" || args[0] == "-h") {
			return "help"
		}
		if len(args) > 0 && args[0] == "--limit" {
			if len(args) < 5 || args[2] != "--queue" || args[4] != "--land" {
				return "use --limit N before --queue with --land"
			}
			if n, err := strconv.Atoi(args[1]); err != nil || n < 1 {
				return "give a positive task limit"
			}
			args = args[2:]
		}
		if len(args) >= 2 && args[0] == "--queue" {
			d, err := time.ParseDuration(args[1])
			if err != nil || d < time.Millisecond || d > planLifetime {
				return "use a queue wait between 1ms and 30m"
			}
			args = args[2:]
			if len(args) > 0 && args[0] == "--land" {
				args = args[1:]
				if len(args) > 0 && args[0] == "--repair" {
					args = args[1:]
				}
				if len(args) > 0 && args[0] == "--resume-edits" {
					args = args[1:]
				}
			}
			if len(args) > 0 && args[0] == "--retry-clean" {
				args = args[1:]
			}
		}
		if len(args) >= 2 && args[0] == "--watchdog" {
			d, err := time.ParseDuration(args[1])
			if err != nil || d < time.Millisecond || d > planLifetime {
				return "use a worker watchdog between 1ms and 30m"
			}
			args = args[2:]
		}
		if len(args) > 0 && strings.HasPrefix(args[0], "--") && args[0] != "--" {
			name, _, _ := strings.Cut(args[0], "=")
			return "unexpected option " + strconv.Quote(name) + ". Check the order and remove duplicates"
		}
		if len(args) < 2 || args[0] != "--" || strings.HasPrefix(args[1], "-") || args[1] == "" {
			return "use kempt worker -- program [args]"
		}
		return ""
	}
	spec, ok := argSpecs[cmd]
	if !ok {
		return ""
	}
	words := 0
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		// A plain `help` asks for help only on its own: `kempt rename help showHelp` renames a
		// function called help, and `kempt commit -m x help` commits a file called help.
		case a == "--help" || a == "-h" || a == "help" && len(args) == 1:
			return "help"
		case contains(spec.values, a):
			if i+1 >= len(args) {
				return a + " needs a value after it"
			}
			if v := args[i+1]; contains(spec.flags, v) || contains(spec.values, v) {
				// `-m --push` read --push as the message, and the command pushed as well
				return a + " needs a value after it (it got the option " + v + ")"
			}
			i++
		case contains(spec.flags, a):
		case strings.HasPrefix(a, "-") && a != "-" && a != "--":
			return "kempt " + cmd + " has no " + a + " option"
		default:
			words++
		}
	}
	if cmd == "land" && contains(args, "--defer") && (len(args) != 2 || !contains(args, "--json")) {
		return "use kempt land --defer --json without other options"
	}
	if cmd == "batch" && contains(args, "--stdin") {
		if contains(args, "--repair") {
			return "use --repair with named branches"
		}
		if words != 0 {
			return "use branch names or --stdin, not both"
		}
	} else if cmd == "batch" && words == 0 {
		return "kempt batch needs the branch names to land"
	}
	if spec.words == 0 && words > 0 {
		return "kempt " + cmd + " takes no names or files, only options"
	}
	if spec.words > 0 && words > spec.words {
		return "kempt " + cmd + " takes " + itoa(spec.words) + " names; it got " + itoa(words)
	}
	return ""
}
