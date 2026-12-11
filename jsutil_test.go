package main

import "testing"

// TestParseJSONKeep: what kempt writes back into a settings file keeps the text of everything it
// didn't change: big and odd-looking numbers, and a lone surrogate that has no character.
func TestParseJSONKeep(t *testing.T) {
	in := `{"big": 12345678901234567890, "f": 1.50, "e": 1E3, "s": "\ud83d", "pair": "😀", "esc": "a\"b"}`
	v, ok := parseJSONKeep(in)
	if !ok {
		t.Fatal("not read")
	}
	want := `{"big":12345678901234567890,"f":1.50,"e":1E3,"s":"\ud83d","pair":"😀","esc":"a\"b"}`
	if got := stringify(v, ""); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	// kempt's own JSON is read as values, as before
	v, _ = parseJSON(`{"pid": 12, "at": 1.5}`)
	if n, ok := v.(*Obj).vals["pid"].(float64); !ok || n != 12 {
		t.Errorf("parseJSON pid: %#v", v.(*Obj).vals["pid"])
	}
}
