package guestagent

import "testing"

func TestParseKey(t *testing.T) {
	cases := []struct {
		spec    string
		ok      bool
		key     string
		mask    int
		mods    int
		command string
	}{
		{"Enter", true, "Enter", 0, 0, ""},
		{"enter", true, "Enter", 0, 0, ""},
		{"ArrowDown", true, "ArrowDown", 0, 0, ""},
		{"a", true, "a", 0, 0, ""},
		{"가", true, "가", 0, 0, ""},
		{"Control+A", true, "A", modCtrl, 1, "selectAll"},
		{"ctrl+c", true, "c", modCtrl, 1, "copy"},
		{"Meta+v", true, "v", modMeta, 1, "paste"},
		{"Control+Shift+Z", true, "Z", modCtrl | modShift, 2, "redo"},
		{"Control+z", true, "z", modCtrl, 1, "undo"},
		{"Shift+Tab", true, "Tab", modShift, 1, ""},
		{"Alt+ArrowLeft", true, "ArrowLeft", modAlt, 1, ""},
		{"Shift++", true, "+", modShift, 1, ""},
		{"", false, "", 0, 0, ""},
		{"Control+", false, "", 0, 0, ""},
		{"Nonsense", false, "", 0, 0, ""},
		{"Foo+A", false, "", 0, 0, ""},
		{"ab", false, "", 0, 0, ""},
	}
	for _, c := range cases {
		got, ok := parseKey(c.spec)
		if ok != c.ok {
			t.Errorf("%q: ok=%v, want %v", c.spec, ok, c.ok)
			continue
		}
		if !ok {
			continue
		}
		if got.main.key != c.key || got.mask != c.mask || len(got.modifiers) != c.mods || got.command != c.command {
			t.Errorf("%q: %+v", c.spec, got)
		}
	}
}
