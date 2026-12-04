package tsextractor

import sitter "github.com/enola-labs/enola/internal/treesitter"

// jsGlobals are the names a JavaScript or TypeScript file can call without importing
// or declaring them because the language, the browser, Node or a test runner puts
// them in scope: `String(x)`, `setTimeout(f)`, `expect(v)`, `describe("…", f)`.
// Called bare, such a name used to be qualified with the caller's directory, as if a
// file beside it declared it, and the relation named a fact that never exists. A name
// the file declares itself is its own, whatever this list says (see directoryName).
//
// `require` and dynamic `import` are not here: they are how a module loads another,
// and are read where imports are.
var jsGlobals = map[string]bool{
	// ECMAScript
	"AggregateError": true, "Array": true, "ArrayBuffer": true, "Atomics": true, "BigInt": true,
	"BigInt64Array": true, "BigUint64Array": true, "Boolean": true, "DataView": true, "Date": true,
	"Error": true, "EvalError": true, "FinalizationRegistry": true, "Float32Array": true,
	"Float64Array": true, "Function": true, "Int16Array": true, "Int32Array": true, "Int8Array": true,
	"Intl": true, "JSON": true, "Map": true, "Math": true, "Number": true, "Object": true,
	"Promise": true, "Proxy": true, "RangeError": true, "ReferenceError": true, "Reflect": true,
	"RegExp": true, "Set": true, "SharedArrayBuffer": true, "String": true, "Symbol": true,
	"SyntaxError": true, "TypeError": true, "URIError": true, "Uint16Array": true,
	"Uint32Array": true, "Uint8Array": true, "Uint8ClampedArray": true, "WeakMap": true,
	"WeakRef": true, "WeakSet": true, "decodeURI": true, "decodeURIComponent": true,
	"encodeURI": true, "encodeURIComponent": true, "escape": true, "eval": true,
	"globalThis": true, "isFinite": true, "isNaN": true, "parseFloat": true, "parseInt": true,
	"unescape": true,
	// Timers and scheduling, in browsers and Node
	"setTimeout": true, "clearTimeout": true, "setInterval": true, "clearInterval": true,
	"setImmediate": true, "clearImmediate": true, "queueMicrotask": true,
	"requestAnimationFrame": true, "cancelAnimationFrame": true, "requestIdleCallback": true,
	"cancelIdleCallback": true, "structuredClone": true,
	// Browser and web platform
	"AbortController": true, "AbortSignal": true, "Blob": true, "BroadcastChannel": true,
	"CustomEvent": true, "DOMParser": true, "Event": true, "EventSource": true, "EventTarget": true,
	"File": true, "FileReader": true, "FormData": true, "Headers": true, "Image": true,
	"IntersectionObserver": true, "MessageChannel": true, "MutationObserver": true,
	"Notification": true, "Request": true, "ResizeObserver": true, "Response": true,
	"TextDecoder": true, "TextEncoder": true, "URL": true, "URLSearchParams": true,
	"WebSocket": true, "Worker": true, "XMLHttpRequest": true, "alert": true, "atob": true,
	"btoa": true, "confirm": true, "fetch": true, "getComputedStyle": true, "matchMedia": true,
	"open": true, "postMessage": true, "prompt": true, "reportError": true,
	// Node
	"Buffer": true,
	// Test runners (Jest, Vitest with globals, Mocha, Jasmine)
	"afterAll": true, "afterEach": true, "beforeAll": true, "beforeEach": true, "describe": true,
	"expect": true, "fdescribe": true, "fit": true, "it": true, "jest": true, "spyOn": true,
	"suite": true, "test": true, "vi": true, "xdescribe": true, "xit": true,
}

// globalCallee is the name of a global a call invokes bare (`fetch(url)`), or "".
// It is asked only of a call that resolved to nothing, so the name is not imported,
// bound or declared by the file.
func (w *tsBodyWalker) globalCallee(call *sitter.Node) string {
	fn := call.ChildByFieldName("function")
	if fn == nil || kindOf(w.kinds, fn) != "identifier" {
		return ""
	}
	if name := nodeText(fn, w.src); jsGlobals[name] {
		return name
	}
	return ""
}
