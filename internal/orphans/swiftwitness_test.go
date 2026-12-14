package orphans

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// swiftStore builds Swift symbols the way the Swift extractor emits them: a type's
// conformances are implements edges, a conformance extension is its own fact
// named Base+Proto, and a method carries its type in the receiver prop.
type swiftStore struct{ facts []facts.Fact }

const swiftDir = "Sources/App"

func (s *swiftStore) add(name, kind string, props map[string]any, rels ...facts.Relation) {
	p := map[string]any{"symbol_kind": kind, "language": "swift", "exported": true}
	for k, v := range props {
		p[k] = v
	}
	s.facts = append(s.facts, facts.Fact{Kind: facts.KindSymbol, Name: swiftDir + "." + name,
		File: swiftDir + "/a.swift", Props: p,
		Relations: append([]facts.Relation{{Kind: facts.RelDeclares, Target: swiftDir}}, rels...)})
}

func (s *swiftStore) typ(name string, conforms ...string) {
	var rels []facts.Relation
	for _, c := range conforms {
		rels = append(rels, implements(c))
	}
	s.add(name, facts.SymbolStruct, nil, rels...)
}

func (s *swiftStore) method(receiver, name string) {
	s.add(receiver+"."+name, facts.SymbolMethod, map[string]any{"receiver": receiver})
}

func (s *swiftStore) reported() map[string]bool {
	st := facts.NewStore()
	st.Add(s.facts...)
	st.BuildGraph()
	out := map[string]bool{}
	for _, o := range Detect(st) {
		out[o.Name[len(swiftDir)+1:]] = true
	}
	return out
}

// A member that satisfies a requirement of a protocol its type conforms to is
// called through the protocol by the standard library, a framework or a
// package. It is a root only when the type names that protocol and the protocol
// declares a requirement of that name; any other member of the same type is
// judged by its references.
func TestSwiftProtocolWitnessesAreRoots(t *testing.T) {
	var s swiftStore
	s.typ("Encoder.KeyedContainer", "KeyedEncodingContainerProtocol", "Sendable")
	s.method("Encoder.KeyedContainer", "encodeNil")
	s.method("Encoder.KeyedContainer", "superEncoder")
	s.method("Encoder.KeyedContainer", "helper")
	// A conformance declared by an extension covers the members of every
	// extension of the type.
	s.typ("Date.RFC1123FormatStyle", "Sendable")
	s.add("RFC1123FormatStyle+FormatStyle", facts.SymbolExtension, nil, implements("FormatStyle"))
	s.method("RFC1123FormatStyle", "format")
	s.method("RFC1123FormatStyle", "pad")
	// Sendable and Equatable declare no method that is called by name here.
	s.typ("Validator", "Sendable")
	s.method("Validator", "count")
	s.method("Validator", "format")
	// A Cocoa delegate's requirements are named after its delegating object.
	s.typ("AppDelegate", "UIResponder", "UIApplicationDelegate", "UNUserNotificationCenterDelegate")
	s.method("AppDelegate", "application")
	s.method("AppDelegate", "applicationDidBecomeActive")
	s.method("AppDelegate", "userNotificationCenter")
	s.method("AppDelegate", "configure")
	s.method("AppDelegate", "applicationsList")
	s.typ("SessionClient", "URLSessionDelegate")
	s.method("SessionClient", "urlSession")
	s.typ("Picker", "UITableViewDelegate")
	s.method("Picker", "tableView")
	s.method("Picker", "scrollViewDidScroll")
	// Xcode previews find a PreviewProvider by its conformance.
	s.typ("ContentView_Previews", "PreviewProvider")
	s.typ("Unused")
	wantReported(t, s.reported(), map[string]bool{
		"Encoder.KeyedContainer.encodeNil":       false,
		"Encoder.KeyedContainer.superEncoder":    false,
		"Encoder.KeyedContainer.helper":          true,
		"RFC1123FormatStyle.format":              false,
		"RFC1123FormatStyle.pad":                 true,
		"Validator.count":                        true,
		"Validator.format":                       true,
		"AppDelegate.application":                false,
		"AppDelegate.applicationDidBecomeActive": false,
		"AppDelegate.userNotificationCenter":     false,
		"AppDelegate.configure":                  true,
		"AppDelegate.applicationsList":           true,
		"SessionClient.urlSession":               false,
		"Picker.tableView":                       false,
		"Picker.scrollViewDidScroll":             false,
		"ContentView_Previews":                   false,
		"Unused":                                 true,
	})
}

// A protocol the repository declares is its own, whatever its name: calls through
// it are recorded, so the table does not apply and its conformers' members are
// judged by their references.
func TestSwiftLocalProtocolIsNotTheFrameworkOne(t *testing.T) {
	var s swiftStore
	s.add("FormatStyle", facts.SymbolInterface, nil)
	s.typ("Local", "FormatStyle")
	s.method("Local", "format")
	s.typ("Delegated", "UIApplicationDelegate")
	s.add("UIApplicationDelegate", facts.SymbolInterface, nil)
	s.method("Delegated", "application")
	wantReported(t, s.reported(), map[string]bool{
		"Local.format":          true,
		"Delegated.application": true,
	})
}

// An associated type of a framework or package protocol is witnessed by a type of
// its name nested in the conformer, and a delegate protocol that refines another
// shares its requirement stem: URLSessionTaskDelegate's are urlSession(_:task:…).
func TestSwiftAssociatedTypeAndRefinedDelegateWitnesses(t *testing.T) {
	var s swiftStore
	s.typ("Handler", "HTTPServerRequestHandler")
	s.add("Handler.RequestContext", facts.SymbolType, nil)
	s.add("Handler.Reader", facts.SymbolType, nil)
	s.add("Handler.ResponseSender", facts.SymbolType, nil)
	s.add("Handler.Scratch", facts.SymbolType, nil)
	s.typ("Confetti", "UIViewRepresentable")
	s.add("Confetti.UIViewType", facts.SymbolType, nil)
	s.typ("Wrapped", "UIViewControllerRepresentable")
	s.add("Wrapped.UIViewControllerType", facts.SymbolType, nil)
	s.typ("SceneDelegate", "UIWindowSceneDelegate")
	s.add("SceneDelegate+URLSessionTaskDelegate", facts.SymbolExtension, nil, implements("URLSessionTaskDelegate"))
	s.method("SceneDelegate", "urlSession")
	s.method("SceneDelegate", "urlSessions")
	wantReported(t, s.reported(), map[string]bool{
		"Handler.RequestContext":       false,
		"Handler.Reader":               false,
		"Handler.ResponseSender":       false,
		"Handler.Scratch":              true,
		"Confetti.UIViewType":          false,
		"Wrapped.UIViewControllerType": false,
		"SceneDelegate.urlSession":     false,
		"SceneDelegate.urlSessions":    true,
	})
}

// AppKit's text field and text view delegates refine NSControlTextEditingDelegate
// and NSTextDelegate, whose requirements are named control… and text… (bughunt 395).
func TestSwiftAppKitRefinedDelegateWitnesses(t *testing.T) {
	var s swiftStore
	s.typ("FieldWatcher", "NSObject", "NSTextFieldDelegate")
	s.method("FieldWatcher", "controlTextDidEndEditing")
	s.method("FieldWatcher", "control")
	s.method("FieldWatcher", "textField")
	s.method("FieldWatcher", "controller")
	s.typ("TextWatcher", "NSObject", "NSTextViewDelegate")
	s.method("TextWatcher", "textDidChange")
	s.method("TextWatcher", "textView")
	s.method("TextWatcher", "texture")
	s.typ("Search", "NSObject", "NSSearchFieldDelegate")
	s.method("Search", "searchFieldDidStartSearching")
	s.method("Search", "controlTextDidChange")
	s.method("Search", "textField")
	wantReported(t, s.reported(), map[string]bool{
		"FieldWatcher.controlTextDidEndEditing": false,
		"FieldWatcher.control":                  false,
		"FieldWatcher.textField":                false,
		"FieldWatcher.controller":               true,
		"TextWatcher.textDidChange":             false,
		"TextWatcher.textView":                  false,
		"TextWatcher.texture":                   true,
		"Search.searchFieldDidStartSearching":   false,
		"Search.controlTextDidChange":           false,
		"Search.textField":                      false,
	})
}

// AppKit calls a drag source, a menu item's validator and a literal's type through
// protocols whose requirements name no delegating object, so each is listed.
func TestSwiftAppKitAndLiteralWitnesses(t *testing.T) {
	var s swiftStore
	s.typ("Card", "NSView", "NSDraggingSource")
	s.method("Card", "draggingSession")
	s.method("Card", "dragHandle")
	s.typ("Panel", "NSView", "NSMenuItemValidation")
	s.method("Panel", "validateMenuItem")
	s.method("Panel", "validate")
	s.typ("Count", "ExpressibleByIntegerLiteral")
	s.add("Count.IntegerLiteralType", facts.SymbolType, nil)
	s.add("Count.Storage", facts.SymbolType, nil)
	s.typ("Label", "ExpressibleByStringLiteral")
	s.add("Label.StringLiteralType", facts.SymbolType, nil)
	s.add("Label.UnicodeScalarLiteralType", facts.SymbolType, nil)
	wantReported(t, s.reported(), map[string]bool{
		"Card.draggingSession":           false,
		"Card.dragHandle":                true,
		"Panel.validateMenuItem":         false,
		"Panel.validate":                 true,
		"Count.IntegerLiteralType":       false,
		"Count.Storage":                  true,
		"Label.StringLiteralType":        false,
		"Label.UnicodeScalarLiteralType": false,
	})
}

// A Swift protocol requirement is a contract, not deletable on its own: one no call
// binds to is not dead code.
func TestSwiftRequirementIsNotAnOrphan(t *testing.T) {
	store := facts.NewStore()
	store.Add(
		facts.Fact{Kind: facts.KindSymbol, Name: "Sources/Lib.Store", File: "Sources/Lib/Store.swift",
			Props: map[string]any{"symbol_kind": facts.SymbolInterface, "language": "swift"}},
		facts.Fact{Kind: facts.KindSymbol, Name: "Sources/Lib.Store.flush", File: "Sources/Lib/Store.swift",
			Props: map[string]any{"symbol_kind": facts.SymbolMethod, "language": "swift", "receiver": "Store", "requirement": true}},
		facts.Fact{Kind: facts.KindSymbol, Name: "Sources/Lib.Store.unused", File: "Sources/Lib/Store.swift",
			Props: map[string]any{"symbol_kind": facts.SymbolMethod, "language": "swift", "receiver": "Store"}},
	)
	syms, refs := collect(store)
	var names []string
	for _, o := range classify(syms, refs, options{Mode: "both", Visibility: "all", deadOnly: true}) {
		names = append(names, o.Name)
	}
	if slices.Contains(names, "Sources/Lib.Store.flush") {
		t.Errorf("a requirement is reported dead: %v", names)
	}
	if !slices.Contains(names, "Sources/Lib.Store.unused") {
		t.Errorf("an ordinary unused method is no longer reported: %v", names)
	}
}

// A Swift init named by its labels is used only through its own type: a call to
// another type's init(from:) keeps neither that init's namesake nor its type alive.
func TestSwiftLabeledInitMatchesOnlyItsType(t *testing.T) {
	sym := func(name, kind string, rels ...facts.Relation) facts.Fact {
		return facts.Fact{Kind: facts.KindSymbol, Name: name, File: "Sources/App/a.swift",
			Props: map[string]any{"symbol_kind": kind, "language": "swift"}, Relations: rels}
	}
	store := facts.NewStore()
	store.Add(
		sym("Sources/App.Used", facts.SymbolStruct),
		sym("Sources/App.Used.init(from:)", facts.SymbolMethod),
		sym("Sources/App.Unused", facts.SymbolStruct),
		sym("Sources/App.Unused.init(from:)", facts.SymbolMethod),
		sym("Sources/App.load", facts.SymbolFunc,
			facts.Relation{Kind: facts.RelCalls, Target: "Sources/App.Used.init(from:)"},
			facts.Relation{Kind: facts.RelInstantiates, Target: "Sources/App.Used"}),
		sym("Sources/App.main", facts.SymbolFunc, facts.Relation{Kind: facts.RelCalls, Target: "Sources/App.load"}),
	)
	syms, refs := collect(store)
	var names []string
	for _, o := range classify(syms, refs, options{Mode: "both", Visibility: "all", deadOnly: true}) {
		names = append(names, o.Name)
	}
	if !slices.Contains(names, "Sources/App.Unused") {
		t.Errorf("Unused is kept alive by another type's init(from:): %v", names)
	}
	if slices.Contains(names, "Sources/App.Used") {
		t.Errorf("Used is reported dead: %v", names)
	}
}

// SwiftPM calls a package plugin's entry through its protocol (bughunt 396).
func TestSwiftPluginEntriesAreWitnesses(t *testing.T) {
	var s swiftStore
	s.typ("Stamp", "BuildToolPlugin")
	s.method("Stamp", "createBuildCommands")
	s.method("Stamp", "helper")
	s.typ("Format", "CommandPlugin", "XcodeCommandPlugin")
	s.method("Format", "performCommand")
	wantReported(t, s.reported(), map[string]bool{
		"Stamp.createBuildCommands": false,
		"Stamp.helper":              true,
		"Format.performCommand":     false,
	})
}
