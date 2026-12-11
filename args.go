package main

// What each command accepts, checked before anything runs. An agent that typed `kempt land --help`
// to read about landing once had its work landed instead (5 times in real sessions, 1-3 Dec 2026):
// commands only looked for the flags they knew and ignored the rest.

import "strings"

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
	"sync":     {flags: []string{"--squash"}, values: []string{"-m"}},
	"commit":   {values: []string{"-m"}, words: -1},
	"land":     {flags: []string{"--push", "--squash", "--anyway", "--json"}, values: []string{"-m", "--replaces"}},
	"rename":   {flags: []string{"--dry-run", "--no-check"}, values: []string{"--in", "--file"}, words: 2},
}

// checkArgs: "" if cmd can run with these arguments; "help" if help was asked for; otherwise what
// is wrong, in words. Commands kempt runs itself (hook, merge-driver, debug) aren't listed.
func checkArgs(cmd string, args []string) string {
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
	if spec.words == 0 && words > 0 {
		return "kempt " + cmd + " takes no names or files, only options"
	}
	if spec.words > 0 && words > spec.words {
		return "kempt " + cmd + " takes " + itoa(spec.words) + " names; it got " + itoa(words)
	}
	return ""
}
