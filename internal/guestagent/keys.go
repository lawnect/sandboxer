package guestagent

import (
	"strings"
	"unicode/utf8"
)

// keyDef는 이름 있는 키의 DevTools 입력 값이다.
type keyDef struct {
	key  string
	code string
	vk   int
	text string // 글자를 만드는 키만
}

// DevTools 키 이벤트의 modifiers 비트.
const (
	modAlt   = 1
	modCtrl  = 2
	modMeta  = 4
	modShift = 8
)

var namedKeys = map[string]keyDef{
	"enter": {"Enter", "Enter", 13, "\r"}, "return": {"Enter", "Enter", 13, "\r"},
	"tab": {"Tab", "Tab", 9, ""}, "escape": {"Escape", "Escape", 27, ""}, "esc": {"Escape", "Escape", 27, ""},
	"backspace": {"Backspace", "Backspace", 8, ""}, "delete": {"Delete", "Delete", 46, ""},
	"space": {" ", "Space", 32, " "}, "insert": {"Insert", "Insert", 45, ""},
	"arrowleft": {"ArrowLeft", "ArrowLeft", 37, ""}, "arrowup": {"ArrowUp", "ArrowUp", 38, ""},
	"arrowright": {"ArrowRight", "ArrowRight", 39, ""}, "arrowdown": {"ArrowDown", "ArrowDown", 40, ""},
	"left": {"ArrowLeft", "ArrowLeft", 37, ""}, "up": {"ArrowUp", "ArrowUp", 38, ""},
	"right": {"ArrowRight", "ArrowRight", 39, ""}, "down": {"ArrowDown", "ArrowDown", 40, ""},
	"home": {"Home", "Home", 36, ""}, "end": {"End", "End", 35, ""},
	"pageup": {"PageUp", "PageUp", 33, ""}, "pagedown": {"PageDown", "PageDown", 34, ""},
	"f1": {"F1", "F1", 112, ""}, "f2": {"F2", "F2", 113, ""}, "f3": {"F3", "F3", 114, ""}, "f4": {"F4", "F4", 115, ""},
	"f5": {"F5", "F5", 116, ""}, "f6": {"F6", "F6", 117, ""}, "f7": {"F7", "F7", 118, ""}, "f8": {"F8", "F8", 119, ""},
	"f9": {"F9", "F9", 120, ""}, "f10": {"F10", "F10", 121, ""}, "f11": {"F11", "F11", 122, ""}, "f12": {"F12", "F12", 123, ""},
}

var modifierKeys = map[string]struct {
	def keyDef
	bit int
}{
	"control": {keyDef{"Control", "ControlLeft", 17, ""}, modCtrl}, "ctrl": {keyDef{"Control", "ControlLeft", 17, ""}, modCtrl},
	"alt": {keyDef{"Alt", "AltLeft", 18, ""}, modAlt}, "option": {keyDef{"Alt", "AltLeft", 18, ""}, modAlt},
	"shift": {keyDef{"Shift", "ShiftLeft", 16, ""}, modShift},
	"meta":  {keyDef{"Meta", "MetaLeft", 91, ""}, modMeta}, "cmd": {keyDef{"Meta", "MetaLeft", 91, ""}, modMeta}, "command": {keyDef{"Meta", "MetaLeft", 91, ""}, modMeta},
}

// keyCombo는 "Control+Shift+A" 같은 키 조합이다.
type keyCombo struct {
	modifiers []keyDef // 누르는 순서
	mask      int
	main      keyDef
	command   string // 편집 단축키가 부르는 편집 명령(Linux에서는 호스트가 명령을 붙여 줘야 한다)
}

// 편집 단축키(Ctrl+키)가 부르는 명령.
var editCommands = map[string]string{"a": "selectAll", "c": "copy", "x": "cut", "v": "paste", "z": "undo", "y": "redo"}

// parseKey는 키 조합 문자열을 해석한다. 마지막 조각이 주 키이고 앞은 수식키다.
// 한 글자(한글 포함)는 그 글자의 키 이벤트가 된다.
func parseKey(spec string) (keyCombo, bool) {
	var modNames []string
	var mainName string
	switch {
	case spec == "+":
		mainName = "+"
	case strings.HasSuffix(spec, "++"):
		// "+" 자체를 누르려면 "Shift++"처럼 쓴다.
		mainName = "+"
		modNames = strings.Split(spec[:len(spec)-2], "+")
	default:
		parts := strings.Split(spec, "+")
		mainName = parts[len(parts)-1]
		modNames = parts[:len(parts)-1]
	}
	var combo keyCombo
	for _, name := range modNames {
		mod, ok := modifierKeys[strings.ToLower(name)]
		if !ok {
			return keyCombo{}, false
		}
		combo.modifiers = append(combo.modifiers, mod.def)
		combo.mask |= mod.bit
	}
	if def, ok := namedKeys[strings.ToLower(mainName)]; ok {
		combo.main = def
	} else if utf8.RuneCountInString(mainName) == 1 {
		r, _ := utf8.DecodeRuneInString(mainName)
		combo.main = charKey(r)
	}
	if combo.main.key == "" {
		return keyCombo{}, false
	}
	if combo.mask&(modCtrl|modMeta) != 0 {
		combo.command = editCommands[strings.ToLower(combo.main.key)]
		if strings.EqualFold(combo.main.key, "z") && combo.mask&modShift != 0 {
			combo.command = "redo"
		}
	}
	return combo, true
}

// charKey는 글자 하나의 키 정의다. 영문자·숫자는 물리 키 이름을 붙이고, 그 밖의 글자는 글자만 싣는다.
func charKey(r rune) keyDef {
	s := string(r)
	switch {
	case r >= 'a' && r <= 'z':
		return keyDef{s, "Key" + strings.ToUpper(s), int(r - 'a' + 'A'), s}
	case r >= 'A' && r <= 'Z':
		return keyDef{s, "Key" + s, int(r), s}
	case r >= '0' && r <= '9':
		return keyDef{s, "Digit" + s, int(r), s}
	}
	return keyDef{s, "", 0, s}
}
