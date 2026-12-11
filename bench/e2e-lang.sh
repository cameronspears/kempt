#!/bin/bash
# The whole loop in Go (on a copy of kempt itself), Python and Rust: agents in worktrees rename a
# function, call the old name, add functions at the same spot, add imports and fields to the same
# block, edit a function another agent is changing, and land at the same moment. Exits 1 if any
# outcome is wrong (the safety net runs it).
# Usage: bench/e2e-lang.sh <workdir> [go py rs]
set -u; HERE=$(cd "$(dirname "$0")/.." && pwd); CLI="$HERE/kempt"; W=$1; shift
LANGS=${*:-go py rs}
case "$W" in /*) ;; *) W="$PWD/$W" ;; esac
kempt() { "$CLI" "$@"; }
rm -rf "$W"; mkdir -p "$W"; bad=0
want() { if eval "$2"; then echo "ok    $1"; else echo "WRONG $1"; bad=1; fi; }
# edit <file> <python expression on s>: an agent's edit
edit() { python3 -c "import sys; p=sys.argv[1]; s=open(p).read(); s=$2; open(p,'w').write(s)" "$1"; }
# repo <name> <check>: main checked out in <name>/main with the project, agents A..H in worktrees
repo() {
  cd "$W/$1"; git init -q -b main main 2>/dev/null; cd main; git config user.email a@a; git config user.name a
  git add -A; git commit -qm base; kempt setup >/dev/null; git config kempt.check "$2"; git checkout -q --detach
  for a in A B C D E F; do git worktree add -q ../$a -b agent-$a main; done
}
land() { for a in "$@"; do (cd "$W/$L/$a" && kempt land --json > ../$a.json 2>&1) & done; wait; }
landed() { python3 -c "import json,sys; sys.exit(not json.load(open('$W/$L/$1.json'))['ok'])" 2>/dev/null; }

for L in $LANGS; do
  echo "-- $L"; mkdir -p "$W/$L/main"
  case $L in
  go) git -C "$HERE" archive HEAD | tar -x -C "$W/$L/main"; F=merge.go; G=diff3.go; OLD=splitLines; NEW=splitTextLines
      CHECK="go vet ./..."; FN1='func addedByA() int { return 1 }'; FN2='func addedByB() int { return 2 }'
      SPOT='// Plain git line merge.'; N1=addedByA; N2=addedByB; HOOK='splitLines(text)'; CALL='func useOld() []string { return splitLines("a\\nb") }'
      IMP1='"unicode"'; IMP2='"bytes"'; USE1='var _ = unicode.IsUpper'; USE2='var _ = bytes.Equal' ;;
  py) cat > "$W/$L/main/app.py" <<'EOF'
import os


def split_lines(t):
    return t.splitlines(True)


class Shape:
    def area(self):
        return 0

    def name(self):
        return "shape"


def main():
    print(split_lines("a\nb"), os.sep)
EOF
      cp "$W/$L/main/app.py" "$W/$L/main/other.py"; perl -pi -e 's/^def split_lines/def other_lines/; s/split_lines\("a/other_lines("a/' "$W/$L/main/other.py"
      F=app.py; G=other.py; OLD=split_lines; NEW=split_text_lines; CHECK="python3 -c 'import app, other' && ! grep -rn '<<<<<<<' *.py"
      FN1='def added_by_a():\n    return 1\n\n\n'; FN2='def added_by_b():\n    return 2\n\n\n'; SPOT='def main():'; N1=added_by_a; N2=added_by_b; HOOK='print(split_lines('
      CALL='def use_old():\n    from app import split_lines\n    return split_lines("x")\n'
      IMP1='import sys'; IMP2='import json'; USE1='X = sys.maxsize'; USE2='Y = json.dumps' ;;
  rs) mkdir -p "$W/$L/main/src"; printf '[package]\nname = "e2e"\nversion = "0.1.0"\nedition = "2021"\n\n[dependencies]\n' > "$W/$L/main/Cargo.toml"
      printf 'target\n' > "$W/$L/main/.gitignore"
      cat > "$W/$L/main/src/main.rs" <<'EOF'
use std::fmt;

mod other;

pub fn split_lines(t: &str) -> Vec<&str> {
    t.lines().collect()
}

pub struct Shape {
    pub sides: u32,
}

impl fmt::Display for Shape {
    fn fmt(&self, f: &mut fmt::Formatter) -> fmt::Result {
        write!(f, "{}", self.sides)
    }
}

fn main() {
    println!("{:?} {} {}", split_lines("a\nb"), Shape { sides: 3 }, other::other_lines("c").len());
}
EOF
      printf 'pub fn other_lines(t: &str) -> Vec<&str> {\n    t.lines().collect()\n}\n' > "$W/$L/main/src/other.rs"
      F=src/main.rs; G=src/other.rs; OLD=split_lines; NEW=split_text_lines; CHECK="cargo check --quiet"
      FN1='pub fn added_by_a() -> u32 {\n    1\n}\n\n'; FN2='pub fn added_by_b() -> u32 {\n    2\n}\n\n'; SPOT='fn main() {'; N1=added_by_a; N2=added_by_b; HOOK='println!('
      CALL='\npub fn use_old() -> usize {\n    crate::split_lines("x").len()\n}\n'
      IMP1='use std::collections::HashMap;'; IMP2='use std::collections::HashSet;'; USE1='pub type M = HashMap<u8, u8>;'; USE2='pub type S = HashSet<u8>;' ;;
  esac
  repo "$L" "$CHECK"
  # A renames OLD -> NEW everywhere, the way an agent does it by hand. B adds a call to OLD.
  cd ../A; git ls-files -z | xargs -0 perl -pi -e "s/\\b$OLD\\b/$NEW/g"; git commit -qam "A renames $OLD"
  cd ../B; edit "$G" "s + r'''$(printf "$CALL")'''"; git commit -qam "B calls $OLD"
  # C and D each add a new function at the same spot; E and F each add an import (and use it)
  cd ../C; edit "$F" "s.replace('$SPOT', '''$(printf "$FN1")\n''' + '$SPOT', 1)"; git commit -qam "C adds a function"
  cd ../D; edit "$F" "s.replace('$SPOT', '''$(printf "$FN2")\n''' + '$SPOT', 1)"; git commit -qam "D adds a function"
  case $L in
  go) for x in "E|$IMP1|$USE1" "F|$IMP2|$USE2"; do a=${x%%|*}; r=${x#*|}; i=${r%%|*}; u=${r#*|}
        cd ../$a; edit "$F" "s.replace('import (\n', 'import (\n\t$i\n', 1) + '\n$u\n'"; git commit -qam "$a imports"; done ;;
  py) for x in "E|$IMP1|$USE1" "F|$IMP2|$USE2"; do a=${x%%|*}; r=${x#*|}; i=${r%%|*}; u=${r#*|}
        cd ../$a; edit "$F" "s.replace('import os\n', 'import os\n$i\n', 1).replace('\n\nclass Shape', '\n\n$u\n\n\nclass Shape', 1)"; git commit -qam "$a imports"; done ;;
  rs) for x in "E|$IMP1|$USE1" "F|$IMP2|$USE2"; do a=${x%%|*}; r=${x#*|}; i=${r%%|*}; u=${r#*|}
        cd ../$a; edit "$F" "s.replace('use std::fmt;\n', 'use std::fmt;\n$i\n', 1).replace('\nmod other;', '\n$u\n\nmod other;', 1)"; git commit -qam "$a imports"; done ;;
  esac
  cd ../main
  cd "$W/$L/main"; n=0; for p in agent-C:agent-D agent-E:agent-F; do git -c merge.kempt.driver='git merge-file %A %O %B' merge-tree --write-tree ${p%:*} ${p#*:} >/dev/null 2>&1 || n=$((n+1)); done
  echo "plain git: $n of 2 same-spot pairs conflict"
  # The clash warning: C is about to edit a function A's rename changed: C hears about it first
  hookjson=$(python3 -c "import json,sys; print(json.dumps({'tool_name':'Edit','tool_input':{'file_path':sys.argv[1],'old_string':sys.argv[2],'new_string':'x'},'cwd':sys.argv[3]}))" "$W/$L/C/$F" "$HOOK" "$W/$L/C")
  warn=$(cd "$W/$L/C" && echo "$hookjson" | kempt hook 2>&1)
  want "$L: about to edit a function A is changing, C is warned" "grep -q 'agent-A' <<<\"\$warn\""
  land A; land B C D E F
  m() { git -C "$W/$L/main" show main:"$1"; }
  for a in A B C D E F; do want "$L: $a lands" "landed $a"; done
  want "$L: B's call to $OLD was carried over to $NEW" "! m $G | grep -qw '$OLD' && m $G | grep -qw '$NEW'"
  want "$L: both new functions are on main" "m $F | grep -q $N1 && m $F | grep -q $N2"
  want "$L: both imports are on main" "m $F | grep -qF '${IMP1}' && m $F | grep -qF '${IMP2}'"
  rm -rf "$W/$L/check"; git -C "$W/$L/main" worktree add -q "$W/$L/check" main 2>/dev/null
  want "$L: main passes its check" "(cd '$W/$L/check' && eval \"\$CHECK\") >/dev/null 2>&1"
done
exit $bad
