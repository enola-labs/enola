package pythonextractor

import (
	"slices"
	"testing"
)

const protocolBase = `from typing import Protocol


class Explorable(Protocol):
    def get_query_result(self, query): ...

    def get_query_str(self, query): ...

    @property
    def id(self): ...


class Cipher(Protocol):
    def decrypt(self, msg, ttl=None): ...

    def encrypt(self, msg): ...


class Closer(Protocol):
    def close(self): ...


class Partial(Protocol):
    def get_query_result(self, query): ...

    def render(self): ...
`

const protocolImpls = `class ExploreMixin:
    def get_query_result(self, query):
        return open(query).read()

    def get_query_str(self, query):
        return str(query)


class Table(ExploreMixin):
    id = 1


class KmsHook:
    def decrypt(self, key_name, ciphertext):
        return open(key_name).read()

    def encrypt(self, key_name, plaintext):
        return open(key_name).read()


class NullCipher:
    def decrypt(self, msg, ttl=None):
        return msg

    def encrypt(self, msg):
        return msg


class Handle:
    def close(self):
        return open("x").close()
`

const protocolUse = `from app.base import Cipher, Explorable, Closer, Partial


class Processor:
    def __init__(self, source: Explorable, handle: Closer, other: Partial):
        self.source = source
        self.handle = handle
        self.other = other

    def _execute(self, query):
        return self.source.get_query_result(query)

    def fallback(self, queries):
        for q in queries:
            self._execute(q)

    def finish(self):
        return self.handle.close()

    def partial(self, q):
        return self.other.get_query_result(q)


def decode(cipher: Cipher, token):
    return cipher.decrypt(token)
`

// A call typed by a Protocol reaches the I/O of the classes that implement it by
// structure; a one-method Protocol and a Protocol no class fully implements do
// not.
func TestProtocolStubReachesStructuralImplementersIO(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"app/__init__.py": "",
		"app/base.py":     protocolBase,
		"app/impls.py":    protocolImpls,
		"app/use.py":      protocolUse,
	})
	if !pyIO(pySym(t, ff, "base.Explorable.get_query_result")) {
		t.Error("Explorable.get_query_result must be performs_io: Table implements Explorable through ExploreMixin")
	}
	exec := pySym(t, ff, "use.Processor._execute")
	if !pyIO(exec) {
		t.Error("_execute calls the Protocol and must be performs_io")
	}
	fallback := pySym(t, ff, "use.Processor.fallback")
	if got := pyStrings(fallback.PropAny("calls_in_loop")); !slices.Contains(got, "app/use.Processor._execute") {
		t.Errorf("fallback calls_in_loop = %v, want _execute", got)
	}
	if !pyIO(fallback) {
		t.Error("fallback reaches I/O per query and must be performs_io")
	}
	// A class whose methods take other arguments does not implement it, whatever
	// their names.
	if pyIO(pySym(t, ff, "base.Cipher.decrypt")) || pyIO(pySym(t, ff, "use.decode")) {
		t.Error("Cipher.decrypt must not be performs_io: KmsHook.decrypt takes (key_name, ciphertext), not (msg)")
	}
	for _, f := range ff {
		if f.PropAny(propParamShape) != nil {
			t.Fatalf("%s keeps %s: working data must not reach the facts", f.Name, propParamShape)
		}
	}
	for _, name := range []string{"base.Closer.close", "use.Processor.finish", "base.Partial.get_query_result", "use.Processor.partial"} {
		if pyIO(pySym(t, ff, name)) {
			t.Errorf("%s must not be performs_io: a one-method Protocol, or one no class fully implements, is not matched", name)
		}
	}
}
