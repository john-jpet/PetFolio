package parser

import (
	"testing"
)

func parseGD(t *testing.T, name, src string) *ParsedFile {
	t.Helper()
	p, err := NewGDScriptParser()
	if err != nil {
		t.Fatalf("NewGDScriptParser: %v", err)
	}
	t.Cleanup(p.Close)
	pf, err := p.Parse(name, []byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return pf
}

func gdSymbol(pf *ParsedFile, name string) (Symbol, bool) {
	for _, s := range pf.Symbols {
		if s.Name == name {
			return s, true
		}
	}
	return Symbol{}, false
}

// Taken from the shape of Scripts/audio_manager.gd: an unnamed script that
// extends a node type, holds typed members, and defines lifecycle plus public
// methods.
const gdFixture = `extends Node

# Players keyed by sound name.
var _players: Dictionary = {}
@export var master_volume: float = 1.0
const MAX_STREAMS := 8

signal word_found(word)

func _ready() -> void:
	var sounds := {
		"select": "res://Assets/Audio/select.mp3",
	}
	for key in sounds:
		var player := AudioStreamPlayer.new()
		add_child(player)

func play(key: String) -> void:
	if _players.has(key):
		_players[key].play()

static func make_player() -> AudioStreamPlayer:
	return AudioStreamPlayer.new()
`

func TestGDScriptExtractsMembers(t *testing.T) {
	pf := parseGD(t, "Scripts/audio_manager.gd", gdFixture)

	if pf.Language != LanguageGDScript {
		t.Errorf("language = %q, want gdscript", pf.Language)
	}
	if pf.Package != "Scripts" {
		t.Errorf("namespace = %q, want Scripts", pf.Package)
	}

	// An unnamed script is known by its file stem, the way Godot refers to it.
	cls, ok := gdSymbol(pf, "audio_manager")
	if !ok || cls.Kind != KindClass {
		t.Fatalf("script class missing; symbols=%v", pf.Symbols)
	}
	if cls.Signature != "class audio_manager extends Node" {
		t.Errorf("signature = %q", cls.Signature)
	}

	for _, tc := range []struct {
		name string
		kind SymbolKind
	}{
		{"_ready", KindMethod},
		{"play", KindMethod},
		{"make_player", KindMethod},
		{"_players", KindVariable},
		{"master_volume", KindVariable},
		{"MAX_STREAMS", KindConstant},
		{"word_found", KindField},
	} {
		s, ok := gdSymbol(pf, tc.name)
		if !ok {
			t.Errorf("missing %q", tc.name)
			continue
		}
		if s.Kind != tc.kind {
			t.Errorf("%s kind = %q, want %q", tc.name, s.Kind, tc.kind)
		}
	}
}

func TestGDScriptMethodsHangOffTheScriptClass(t *testing.T) {
	pf := parseGD(t, "Scripts/audio_manager.gd", gdFixture)

	s, ok := gdSymbol(pf, "play")
	if !ok {
		t.Fatal("play not found")
	}
	// Without the parent link a GDScript repository is a flat bag of methods
	// with nothing tying them to the node they belong to.
	if s.ParentSymbol != "Scripts.audio_manager" {
		t.Errorf("ParentSymbol = %q, want Scripts.audio_manager", s.ParentSymbol)
	}
	if s.QualifiedName != "Scripts.audio_manager.play" {
		t.Errorf("QualifiedName = %q", s.QualifiedName)
	}
}

// Locals are excluded by spec §11.4; `var` appears in both positions here, so
// this is the test that keeps them apart.
func TestGDScriptIgnoresLocalVariables(t *testing.T) {
	pf := parseGD(t, "Scripts/audio_manager.gd", gdFixture)

	for _, banned := range []string{"sounds", "player"} {
		if _, ok := gdSymbol(pf, banned); ok {
			t.Errorf("local %q leaked into symbols", banned)
		}
	}
	if _, ok := gdSymbol(pf, "_players"); !ok {
		t.Error("class-scope var was dropped along with the locals")
	}
}

func TestGDScriptVisibilityConventions(t *testing.T) {
	pf := parseGD(t, "Scripts/audio_manager.gd", gdFixture)

	if s, _ := gdSymbol(pf, "_ready"); s.Visibility != VisibilityUnexported {
		t.Errorf("_ready visibility = %q, want unexported (leading underscore)", s.Visibility)
	}
	if s, _ := gdSymbol(pf, "play"); s.Visibility != VisibilityExported {
		t.Errorf("play visibility = %q, want exported", s.Visibility)
	}
	// @export puts a member on the node's editor surface, regardless of name.
	if s, _ := gdSymbol(pf, "master_volume"); s.Visibility != VisibilityExported {
		t.Errorf("@export var visibility = %q, want exported", s.Visibility)
	}
}

func TestGDScriptClassNameOverridesFileStem(t *testing.T) {
	const src = `class_name AudioManager
extends Node

func play() -> void:
	pass
`
	pf := parseGD(t, "Scripts/audio_manager.gd", src)

	if _, ok := gdSymbol(pf, "AudioManager"); !ok {
		t.Errorf("declared class_name not used; symbols=%v", pf.Symbols)
	}
	s, _ := gdSymbol(pf, "play")
	if s.QualifiedName != "Scripts.AudioManager.play" {
		t.Errorf("QualifiedName = %q, want Scripts.AudioManager.play", s.QualifiedName)
	}
}

func TestGDScriptResourceReferencesBecomeImports(t *testing.T) {
	const src = `extends Node

const TileScene := preload("res://Scenes/tile.tscn")

func spawn() -> void:
	var s = load("res://Scenes/popup.tscn")
`
	pf := parseGD(t, "Scripts/main.gd", src)

	got := map[string]bool{}
	for _, i := range pf.Imports {
		got[i.Path] = true
	}
	for _, want := range []string{"res://Scenes/tile.tscn", "res://Scenes/popup.tscn"} {
		if !got[want] {
			t.Errorf("missing resource import %q; got %v", want, got)
		}
	}
}

func TestGDScriptExtendsAnotherScriptIsAnImport(t *testing.T) {
	pf := parseGD(t, "Scripts/child.gd", "extends \"res://Scripts/base.gd\"\n")

	found := false
	for _, i := range pf.Imports {
		if i.Path == "res://Scripts/base.gd" {
			found = true
		}
	}
	if !found {
		t.Errorf("extends-by-path not recorded as an import; got %v", pf.Imports)
	}
}

func TestGDScriptInnerClass(t *testing.T) {
	const src = `extends Node

class Entry:
	var key: String
	func describe() -> String:
		return key

func top() -> void:
	pass
`
	pf := parseGD(t, "Scripts/store.gd", src)

	entry, ok := gdSymbol(pf, "Entry")
	if !ok || entry.Kind != KindClass {
		t.Fatalf("inner class missing; symbols=%v", pf.Symbols)
	}
	// A method of the inner class must not be attributed to the script.
	d, ok := gdSymbol(pf, "describe")
	if !ok {
		t.Fatal("inner method missing")
	}
	if d.ParentSymbol != "Scripts.store.Entry" {
		t.Errorf("describe parent = %q, want Scripts.store.Entry", d.ParentSymbol)
	}
	// And one after the block must return to the script.
	top, _ := gdSymbol(pf, "top")
	if top.ParentSymbol != "Scripts.store" {
		t.Errorf("top parent = %q, want Scripts.store (block should have closed)", top.ParentSymbol)
	}
}
