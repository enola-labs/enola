package cppextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A function that logs does not perform the logger's I/O; one that sends on a socket
// does, though the socket class reports errors by the same method names.
func TestCppLoggerMethodsAreOpaqueToIO(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/log.h": `class Msg { public: static void Info(const char *); static void Warning(const char *); static void Error(const char *); static void Save(const char *); };
class Sock { public: void Info(const char *); void Warning(const char *); void Error(const char *); void Send(const char *); };
void logs(); void sends(); void saves();`,
		"src/log.cpp": `#include "log.h"
#include <stdio.h>
static void put(const char *s) { FILE *f = fopen(s, "w"); fputs(s, f); }
void Msg::Info(const char *s) { put(s); }
void Msg::Warning(const char *s) { put(s); }
void Msg::Error(const char *s) { put(s); }
void Msg::Save(const char *s) { put(s); }
void Sock::Info(const char *s) { Send(s); }
void Sock::Warning(const char *s) { Send(s); }
void Sock::Error(const char *s) { Send(s); }
void Sock::Send(const char *s) { put(s); }
void logs() { Msg::Error("x"); }
void saves() { Msg::Save("x"); }
void sends() { Sock s; s.Send("x"); }`,
	})
	want := map[string]bool{"src.logs": false, "src.saves": true, "src.sends": true}
	for _, f := range ff {
		expected, ok := want[f.Name]
		if !ok || f.Kind != facts.KindSymbol {
			continue
		}
		if got := f.PropBool("performs_io"); got != expected {
			t.Errorf("%s performs_io = %v, want %v", f.Name, got, expected)
		}
		delete(want, f.Name)
	}
	if len(want) > 0 {
		t.Errorf("no facts for %v", want)
	}
}

// A lazy accessor builds its object once, so calling it is not the builder's I/O. A
// function that rebuilds, or does more than the guard, is no such accessor.
func TestCppLazyAccessorsAreOpaqueToIO(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/gui.cpp": `#include <stdio.h>
void put(const char *s) { FILE *f = fopen(s, "w"); fputs(s, f); }
class Gui { static Gui *_instance; public: static Gui *instance(); static Gui *fresh(); static Gui &ref(); };
Gui *Gui::instance() { /* once */ if(!_instance) { _instance = new Gui; put("x"); } return _instance; }
Gui &Gui::ref() { if(_instance == nullptr) { _instance = new Gui; put("x"); } return *_instance; }
Gui *Gui::fresh() { if(!_instance) { _instance = new Gui; } put("x"); return _instance; }
void lazy() { Gui::instance(); }
void lazyRef() { Gui::ref(); }
void eager() { Gui::fresh(); }`,
	})
	want := map[string]bool{"src.lazy": false, "src.lazyRef": false, "src.eager": true}
	for _, f := range ff {
		if f.PropAny(propLazyAccessor) != nil {
			t.Errorf("%s keeps %s", f.Name, propLazyAccessor)
		}
		if expected, ok := want[f.Name]; ok && f.Kind == facts.KindSymbol {
			if got := f.PropBool("performs_io"); got != expected {
				t.Errorf("%s performs_io = %v, want %v", f.Name, got, expected)
			}
		}
	}
}
