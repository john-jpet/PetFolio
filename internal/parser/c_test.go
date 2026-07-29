package parser

import (
	"strings"
	"testing"
)

func parseC(t *testing.T, name, src string) *ParsedFile {
	t.Helper()
	p, err := NewCParser()
	if err != nil {
		t.Fatalf("NewCParser: %v", err)
	}
	t.Cleanup(p.Close)
	pf, err := p.Parse(name, []byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return pf
}

func symbolNames(pf *ParsedFile, kind SymbolKind) []string {
	var out []string
	for _, s := range pf.Symbols {
		if s.Kind == kind {
			out = append(out, s.Name)
		}
	}
	return out
}

func hasSymbol(pf *ParsedFile, name string, kind SymbolKind) bool {
	for _, s := range pf.Symbols {
		if s.Name == name && s.Kind == kind {
			return true
		}
	}
	return false
}

// Shaped after src/player.c in the NES repositories: static helpers, a public
// entry point, includes, and macros used as tuning constants.
const cSourceFixture = `#include <stdlib.h>
#include "neslib.h"
#include "player.h"

#define PLAYER_SPEED 2
#define GRAVITY 1

// Vertical velocity, carried between frames.
static int player_vy;

static void apply_gravity(void) {
	player_vy += GRAVITY;
}

void player_update(unsigned char pad) {
	apply_gravity();
	if (pad & PAD_LEFT) {
		move_player(-PLAYER_SPEED);
	}
	bank_spr(1);
}
`

func TestCParserExtractsFunctionsAndMacros(t *testing.T) {
	pf := parseC(t, "src/player.c", cSourceFixture)

	if pf.HasSyntaxError {
		t.Errorf("fixture should parse cleanly")
	}
	if pf.Language != LanguageC {
		t.Errorf("language = %q, want c", pf.Language)
	}
	if pf.Package != "src" {
		t.Errorf("namespace = %q, want src", pf.Package)
	}

	for _, name := range []string{"apply_gravity", "player_update"} {
		if !hasSymbol(pf, name, KindFunction) {
			t.Errorf("missing function %q; got %v", name, symbolNames(pf, KindFunction))
		}
	}
	for _, name := range []string{"PLAYER_SPEED", "GRAVITY"} {
		if !hasSymbol(pf, name, KindConstant) {
			t.Errorf("missing macro %q; got %v", name, symbolNames(pf, KindConstant))
		}
	}
	if !hasSymbol(pf, "player_vy", KindVariable) {
		t.Errorf("missing global player_vy; got %v", symbolNames(pf, KindVariable))
	}
}

func TestCParserStaticIsUnexported(t *testing.T) {
	pf := parseC(t, "src/player.c", cSourceFixture)

	for _, s := range pf.Symbols {
		switch s.Name {
		case "apply_gravity":
			if s.Visibility != VisibilityUnexported {
				t.Errorf("static function visibility = %q, want unexported", s.Visibility)
			}
		case "player_update":
			if s.Visibility != VisibilityExported {
				t.Errorf("non-static function visibility = %q, want exported", s.Visibility)
			}
		}
	}
}

func TestCParserIncludesBothDelimiterStyles(t *testing.T) {
	pf := parseC(t, "src/player.c", cSourceFixture)

	got := map[string]bool{}
	for _, i := range pf.Imports {
		got[i.Path] = true
	}
	// Angle-bracket and quoted includes both have to survive delimiter
	// stripping, or half the dependency edges vanish.
	for _, want := range []string{"stdlib.h", "neslib.h", "player.h"} {
		if !got[want] {
			t.Errorf("missing include %q; got %v", want, got)
		}
	}
}

func TestCParserRecordsCalls(t *testing.T) {
	pf := parseC(t, "src/player.c", cSourceFixture)

	byName := map[string]Call{}
	for _, c := range pf.Calls {
		byName[c.ToName] = c
	}
	for _, want := range []string{"apply_gravity", "move_player", "bank_spr"} {
		if _, ok := byName[want]; !ok {
			t.Errorf("missing call to %q; got %v", want, byName)
		}
	}
	if got := byName["apply_gravity"].FromQualifiedName; got != "src.player_update" {
		t.Errorf("call attributed to %q, want src.player_update", got)
	}
	// C linkage cannot be proven from one translation unit, so nothing may be
	// claimed exact (spec §11.6).
	if got := byName["move_player"].Resolution; got != ResolutionProbable {
		t.Errorf("resolution = %q, want probable", got)
	}
	// The adapter must propose a qualified callee, or the indexer has nothing
	// to bind against and the call never becomes an edge.
	if got := byName["apply_gravity"].ToQualifiedName; got != "src.apply_gravity" {
		t.Errorf("ToQualifiedName = %q, want src.apply_gravity", got)
	}
}

const cHeaderFixture = `#ifndef PLAYER_H
#define PLAYER_H

#define MAX_HEALTH 8

typedef struct {
	int x;
	int y;
} Point;

typedef enum {
	STATE_IDLE,
	STATE_RUN,
} PlayerState;

struct Enemy {
	int hp;
};

void player_update(unsigned char pad);
extern int score;
`

func TestCParserHeaderTypesAndPrototypes(t *testing.T) {
	pf := parseC(t, "include/player.h", cHeaderFixture)

	if !hasSymbol(pf, "Point", KindStruct) {
		t.Errorf("missing typedef struct Point; structs=%v", symbolNames(pf, KindStruct))
	}
	if !hasSymbol(pf, "PlayerState", KindEnum) {
		t.Errorf("missing typedef enum PlayerState; enums=%v", symbolNames(pf, KindEnum))
	}
	if !hasSymbol(pf, "Enemy", KindStruct) {
		t.Errorf("missing struct Enemy; structs=%v", symbolNames(pf, KindStruct))
	}
	// Enum constants are referenced by name throughout the code, so they are
	// symbols in their own right.
	for _, name := range []string{"STATE_IDLE", "STATE_RUN"} {
		if !hasSymbol(pf, name, KindConstant) {
			t.Errorf("missing enumerator %q; constants=%v", name, symbolNames(pf, KindConstant))
		}
	}
	// A header prototype is the declaration callers compile against.
	if !hasSymbol(pf, "player_update", KindFunction) {
		t.Errorf("header prototype not recorded; functions=%v", symbolNames(pf, KindFunction))
	}
}

func TestCParserIncludeGuardsAreNotConstants(t *testing.T) {
	pf := parseC(t, "include/player.h", cHeaderFixture)

	// PLAYER_H names the file, not a concept — recording it would put one
	// meaningless constant in the graph for every header in the repository.
	if hasSymbol(pf, "PLAYER_H", KindConstant) {
		t.Errorf("include guard leaked as a constant: %v", symbolNames(pf, KindConstant))
	}
	if !hasSymbol(pf, "MAX_HEALTH", KindConstant) {
		t.Errorf("real macro dropped alongside the guard; got %v", symbolNames(pf, KindConstant))
	}
}

// The .h/.c pairing is the one place C can silently double every function in
// the graph, so it gets its own test.
func TestCParserPrototypeInSourceFileIsNotDuplicated(t *testing.T) {
	const src = `static void helper(void);

static void helper(void) {
	return;
}
`
	pf := parseC(t, "src/main.c", src)

	n := 0
	for _, s := range pf.Symbols {
		if s.Name == "helper" && s.Kind == KindFunction {
			n++
		}
	}
	if n != 1 {
		t.Errorf("helper recorded %d times, want 1 (forward declaration must not duplicate the definition)", n)
	}
}

func TestCParserCapturesLeadingComment(t *testing.T) {
	pf := parseC(t, "src/player.c", cSourceFixture)

	for _, s := range pf.Symbols {
		if s.Name == "player_vy" {
			if !strings.Contains(s.Documentation, "Vertical velocity") {
				t.Errorf("documentation = %q, want the leading comment", s.Documentation)
			}
			return
		}
	}
	t.Fatal("player_vy not found")
}

func TestCParserSurvivesSyntaxError(t *testing.T) {
	// A malformed file must still yield what was recoverable: one bad file
	// cannot fail a repository sync (spec §28.3).
	pf := parseC(t, "src/broken.c", "void ok(void) {}\nvoid broken( {{{\n")

	if !pf.HasSyntaxError {
		t.Error("HasSyntaxError should be set")
	}
	if !hasSymbol(pf, "ok", KindFunction) {
		t.Errorf("recoverable symbol lost; functions=%v", symbolNames(pf, KindFunction))
	}
}
