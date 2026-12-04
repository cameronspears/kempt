package main

import (
	"strings"
	"testing"
)

// TestSoftResetDenialTrunk: a repo whose main is called trunk gets the same guard as main.
func TestSoftResetDenialTrunk(t *testing.T) {
	dir, git, write := testRepo(t)
	git("checkout", "-q", "-b", "trunk")
	git("config", "weft.main", "trunk")
	git("config", "merge.weft.driver", "weft merge %O %A %B %P")
	write("a.txt", "a\n")
	git("add", "a.txt")
	git("commit", "-qm", "one")
	git("checkout", "-q", "-b", "work")
	git("checkout", "-q", "trunk")
	write("a.txt", "b\n")
	git("commit", "-qam", "landed")
	git("checkout", "-q", "work")
	for _, c := range []string{"git reset --soft trunk", "git reset --soft main"} {
		got := softResetDenial(c, dir)
		if want := strings.HasSuffix(c, "trunk"); (got != "") != want {
			t.Errorf("%q: denial %q", c, got)
		}
	}
}
