package javaextractor

import (
	sitter "github.com/enola-labs/enola/internal/treesitter"

	"github.com/enola-labs/enola/internal/facts"
)

// Method references.
//
//	.msgPackProcessor(this::processMsgs)
//	devices.forEach(deviceService::save)
//	ids.stream().map(Device::new)
//
// A method reference hands a method on as a value: a stream runs it there and then,
// a builder keeps it for later. Either way the method is used from the declaration
// the reference is written in, and a method nothing calls but a reference names
// had no caller at all. The reference is a calls edge, resolved as the invocation
// with the same receiver would be, and `Type::new` instantiates the type, as Kotlin's
// callable references already are.
//
// What a reference does is not read from a library's member: `log::info` passed on
// is not an I/O call where it is written. A reference to a method of this
// repository is an edge like any other.

func (w *astWalker) handleMethodReference(node *sitter.Node) {
	owner := w.currentOwner()
	if owner == noOwner {
		return
	}
	recv := firstNamedChild(node)
	last := lastNamedChild(node)
	if recv == nil {
		return
	}
	if last == nil || last.Id() == recv.Id() || kindOf(last) != "identifier" {
		// `Type::new`. `Path[]::new` makes an array, no instance of the type.
		if kindOf(recv) == "array_type" {
			return
		}
		if t := w.targetForType(recv); t != "" {
			w.relate(owner, facts.RelInstantiates, t)
		}
		return
	}
	name := nodeText(last, w.src)
	switch kindOf(recv) {
	case "this":
		if w.currentMethods()[name] {
			w.relate(owner, facts.RelCalls, w.dir+"."+w.enclosingType()+"."+name)
		} else if t := w.enclosingType(); t != "" {
			w.noteMethodReference(name, w.fqn(t), name)
		}
	case "super":
		w.noteSuperCall(name, name, true)
	default:
		w.noteMethodReference(writtenCall(nodeText(recv, w.src), name), w.receiverType(recv), name)
	}
}

// noteMethodReference records a reference on a receiver of declared type, settled
// with the calls by resolveTypedCalls.
func (w *astWalker) noteMethodReference(written, typ, method string) {
	if w.metrics == nil || typ == "" {
		return
	}
	w.metrics.typedCalls = append(w.metrics.typedCalls, typedCall{written: written, typ: typ, method: method, ref: true})
}

// noteSuperCall records a call or a reference on super: the method the enclosing
// type's supertypes declare, looked up above an override the type declares itself.
func (w *astWalker) noteSuperCall(written, method string, ref bool) {
	t := w.enclosingType()
	if w.metrics == nil || t == "" {
		return
	}
	w.metrics.typedCalls = append(w.metrics.typedCalls, typedCall{written: written, typ: w.fqn(t), method: method, ref: ref, above: true})
}
