# C / C++ — what enola extracts

Parsed with tree-sitter-c and tree-sitter-cpp. Detected by a C source (`.c`), a C++
source (`.cpp`/`.cc`/`.cxx`/`.hpp`/…), or a build file (`CMakeLists.txt`, `Makefile`,
`meson.build`, `*.vcxproj`) plus any header. [Metal](#metal) shaders (`.metal`) are read
by the same extractor. Language is recorded **per fact**, so a mixed
tree reports `c` and `cpp` separately rather than collapsing to one.

A `.h` is C++ when its directory or one above it holds a C++ source. Otherwise it is C++
only by its own content, as in a header-only library: it holds a template, a namespace,
a class body or an access specifier, outside comments and directives. A header that asks
which language reads it (`#ifdef __cplusplus`) stays C, as does one beside Objective-C
sources, whose C++ is implemented where enola does not read it. In a header read as C++
by its content, a class named behind an export macro the project defines
(`class DLL_API Name {`) is read as that class; elsewhere the macro is left as written.

Fixture: [`cpp_sample`](../../internal/engine/testdata/repos/cpp_sample/)

## At a glance

| You write | enola stores | Kind |
|---|---|---|
| a source directory | one module per directory | `module` |
| `int foo(void) { … }` | a symbol with `has_body=true` | `symbol` |
| `static int foo(void)` | the same, with `static=true`, `exported=false` | `symbol` |
| a declaration in a header + definition in a `.c` **in the same directory** | **one** merged symbol, not two | `symbol` |
| the same pair split across two directories (`include/` + `src/`) | **one** symbol at the definition, when the defining directory's includes reach the header and nothing else defines the name; otherwise two | `symbol` |
| `#define X`, `const int` | a `constant` symbol | `symbol` |
| `gc->set = xlp_gpio_set;` | a call edge to the assigned function | relation |
| `.lock = fn` in a compound literal | a call edge to `fn` | relation |
| a function name inside a `#define` body | a call edge recovered by a macro pre-pass | relation |
| a token-pasted callback (`_pfx##_name##_show`) | a call edge to the pasted name | relation |
| `shape->draw()` on a base pointer | an edge to the **declared** method, never to an override | relation |
| `virtual void draw();` | a method with `virtual=true` | props |
| `void draw() override;` | `override=true`, and `virtual=true` even though the keyword is not repeated | props |
| `void draw() final;` | `final=true`, plus `override=true` and `virtual=true` (only a virtual member that overrides may be `final`) | props |
| `class Square final : public Shape` | the class with `final=true` — nothing may derive from it; implies nothing about its members | props |
| `int staticCast(int);` | **no** `static` — a name containing a keyword is not a specifier | props |
| a call inside a `for`/`while` | `calls_in_loop` / `calls_in_scaling_loop` | props |

## Symbols, and why `has_body` matters

Overloads share one name, and so one id, as they do in the other extractors: a
fact's id is its repository, kind, name and file, and the signature is in no name.
Two overloads in one file are two facts with one id, and a call to the name reaches
them both; `decl_hash` (set by the store, over each declaration's own lines) says
which declaration a remembered `body_hash` belonged to. The same name in two files
is two ids. A `static` free function or one in an anonymous namespace is named for
its file (`dir.name@file`), so it never shares a name with another file's.

A prototype and a definition are one declaration only when they can be the same
signature: equal parameter types after the tags `struct`, `class`, `enum` and
`union`, with an all-caps token (a macro such as `ARG`) standing for any
parameter, or for the whole list. Equal parameter counts are not enough:
`void f(double)` declared and `void f(int)` defined are two declarations, and so are
two prototypes spelled with different types. A definition that already has a
prototype of its own signature takes no other. The `signature` property keeps the
parameter types and qualifiers as written, without names or defaults, and
`parameter_count` their number; neither is part of any name.

Local includes retain the module import used by architecture analysis and also
import a `file_ref` naming the physical header. An empty header can therefore be
an exported endpoint without being treated as a separate architectural module.

Bare member calls resolve on the declaring class or an unambiguous base. A
simple wrapper inheriting a type parameter, such as `Wrapper<WriteBuffer>`, can
expose that concrete base's members; unresolved arguments and conflicting bases
do not select a target, and that holds for an overloaded member as for any other:
two bases that both declare the name leave the call unresolved. This is declared-member lookup, without runtime dispatch.
A base class written with a scope (`public ns::Base`, `Outer::Inner`, `::Base`) is
looked up as C++ does, from the innermost scope of the class outwards, through
using-declarations and namespace aliases. When the project declares no such type the
relation keeps the name as written, and is never bound by its last part alone.
Fluent chains follow the methods' declared return types. Smart-pointer aliases
expose their pointee for `->` calls; a `.` call keeps the wrapper's identity.
Nested classes can name an outer static field, with local/member shadows respected.
Members inside conditional class regions and literal includes inside initializer
errors are recovered while preserving source locations.

```c
static int omap_reserve(void) { … }
```

```
symbol drivers.omap_reserve   drivers/board.c:12
       props: symbol_kind=function, language=c, static=true, exported=false,
              has_body=true, cyclomatic=1
```

A directory may have dots in its own name: `isp/xnr_1.0.encode` is the function
`encode` of the directory `isp/xnr_1.0`. The dot that ends the directory is the last
one before the name's first `::` or `<`, since an identifier has none.

A header declaration and its definition are the same entity. Merging them means the
symbol has one location — the definition — and one set of callers, instead of a phantom
zero-caller declaration sitting next to the real thing.

A preprocessor conditional inside an expression, or an `else if` behind one, can make
the parser give up on the function and on the file after it: the definition comes back
as loose pieces in one error. The function is then parsed from its own text, and the
file again with that text blanked, so the function has its symbol and calls, and the
file-scope code after it (`module_init(fn);`, tables, later functions) is read as file
scope. That is done only for text that is a whole function: its braces, counted with
each conditional's branches apart, close before any line starting with `}`, and alone
it parses as that one definition, with all branches or, failing that, with the first
of each conditional. A type declaration of the first parse that the second reads as
error debris is kept.

## The three ways a C callback gets its only caller

C code wires behaviour through function pointers, and none of it looks like a call. All
three forms are recovered, because otherwise most of a driver reads as dead code.

**1. Function-pointer field assignment**

```c
static int probe(struct gpio_chip *gc)
{
	gc->set = xlp_gpio_set;          /* plain */
	gc->get = &xlp_gpio_get;         /* address-of */
	ct->chip.irq_mask = mvebu_mask;  /* nested field */
	gc->ngpio = 32;                  /* plain data — must NOT create an edge */
}
```

The first three create a `calls` edge from `probe` to the assigned function. The fourth
assigns an integer and creates nothing — the discriminator is whether the right-hand side
names a known function, not whether the statement is an assignment.

**2. Compound-literal designated initializers**

```c
cfg = (struct regmap_config) {
	.reg_bits = 8,
	.lock     = dio48e_regmap_lock,
	.unlock   = dio48e_regmap_unlock,
};
```

`dio48e_regmap_lock` and `dio48e_regmap_unlock` get inbound edges from the enclosing
function. `.reg_bits = 8` does not.

**3. References that exist only inside macro bodies**

A function named only in a `#define` replacement list is invisible to the AST — the
preprocessor would have to run first. A project-wide macro pre-pass recovers both the call
position and the value position:

```c
#define ATTR_PERM(_pfx, _name, _perm)                        \
	static struct configfs_attribute _pfx##attr_##_name = {  \
		.show  = _pfx##_name##_show,                         \
		.store = _pfx##_name##_store,                        \
	}
```

The pre-pass is **project-wide, not include-scoped**, so the pasted `cfg_label_show` /
`cfg_label_store` callbacks are recovered even though the invoking file does not literally
`#include` the header that defines the macro. Following `#include` graphs exactly would
lose these, and the kernel's sysfs and configfs attribute surfaces are built almost
entirely this way.

## Loops

```
symbol drivers.constant_loop   drivers/loops.cpp:12
       props: loop_count=1, loop_depth=1, scaling_loop_depth=0,
              calls_in_loop=[drivers.step], calls_in_scaling_loop=[]
```

Same model as [Go](go.md#loops-for-n1-hunting) and [Ruby](ruby.md): a constant-bounded
loop records the call but keeps the scaling set empty rather than absent.

A `for` is constant-bounded only when it both starts and stops at a constant. `for (int i
= n - 1; i >= 0; i--)` compares against a literal and walks all *n*, so it scales.
`calls_in_scaling_loop_depth` gives the scaling depth each in-loop call sits at.

## C++ specifics

Namespaces, templates and class methods are extracted, with header and source methods
merged into one symbol as above. A symbol name carries its directory, so the usual C++
split (declaration in `include/`, definition in `src/`) is joined by a pass of its own:
a bodiless declaration becomes one symbol with its definition in another directory when
every definition of that scoped name lies in that one directory, that directory's
includes reach the declaring header (for a namespace- or class-qualified name, may reach
it through an include the index cannot place), each declaration has a definition of its
signature there, and the definition's own directory holds no prototype of it (a header
elsewhere is then a vendored copy's). The joined symbol sits at the definition and
carries the declaration's `virtual`, `override` and `final`. A free function keeps the
definition's name; a class member keeps the name its class gives it, and the
declaration's module, so what lists a class's members still finds it. A caller that
includes only the header binds to it. Two definitions stay apart, and so does a
declaration whose definition's directory cannot include it. The fixture below is split
this way on purpose; a same-directory pair is pinned by `qualifiers_test.go`.

The virtual specifiers are read from the AST, not from the declaration's text:
`virtual` and `static` are children of the declaration, `override` and `final` hang off
the function declarator. Reading the text instead would tag a member named `staticCast`
or `callVirtual` with a specifier it does not have — and in C a spurious `static` also
flips `exported=false`, which moves the symbol into the "safe to delete" half of the
orphan report. One shape defeats a scan of named specifier children alone: **stacked
macro attributes**. `ATTR1 ATTR2 static bool f()` absorbs `ATTR1` as the return type,
and error recovery re-tokenizes `static` (or `virtual`) as a plain identifier inside an
`ERROR` node — the specifier exists in the tree, but not as a specifier node. The scan
recovers those keywords from the `ERROR` span on exact whole-token text only: no
identifier can be *named* `static` or `virtual`, so the recovery cannot re-invent what
the text scan used to. Without it, paired attribute macros (gtest's `GTEST_ATTRIBUTE_*`,
absl and Qt attributes, MSVC `__declspec` pairs) silently drop real specifiers.

A macro before a return type can break the name instead: in
`LIB_API std::vector<int> items(int a);` the grammar may read the macro as the type and
the type as the scope of the name, with a `::` it supplies itself. A supplied `::`
qualifies nothing, so the function keeps its own name and takes its return type from
what was read as a scope. Such a function carries `behind_macro`, and an unreferenced
one is a low-confidence orphan: what uses it is often a binding or a pointer table.

A call statement with an argument that constructs a dependent type,
`copy(a, typename Traits<T>::tag());`, parses as the declarator of a function. Inside a
body it is the call.

`override` and `final` are recorded because they change what a symbol *is*, not just how
it is spelled. A C++11 override does not repeat the base's `virtual`, so with no
specifier stored it is indistinguishable from an ordinary method: `find_orphans` reports
it as unreferenced dead code, when in fact it is reached through the base and cannot be
deleted in isolation. Both specifiers imply `virtual=true` — that is a language
guarantee, not a dispatch guess. A `final` spelled on a **type** (`class Square final :
public Shape`) is the other use of the word: it is recorded on the class fact alone,
means nothing may derive from it, and implies nothing about that class's members.
Fixture: [`shapes.hpp`](../../internal/engine/testdata/repos/cpp_sample/include/shapes.hpp),
with its out-of-line half in [`shapes.cpp`](../../internal/engine/testdata/repos/cpp_sample/drivers/shapes.cpp).

A member that **returns a reference** is descended the way a pointer return is. The
grammar tags the wrapped node as field `declarator` on `pointer_declarator` and leaves it
untagged on `reference_declarator` — the `&` and the operand are both bare children — so a
walk written against that field follows `float* ptr()` and stops dead at `const float&
Get_Factory() const`. The member then falls through to the data-member branch, which looks
for the same field: no declaration, no definition, no callers, no orphan entry. One rule
(`declaratorChild`) descends every declarator wrapper now — trust the field where the
grammar supplies it, otherwise the first child that is itself a declarator, then the first
named child. Local declarations already needed that step (`referencedDeclarator`); members
and out-of-line definitions did not have it, which is how 1,397 of 52,766 symbols in a
3,274-file engine tree went missing with no symptom but a short symbol list — every
`operator=` returning `T&` among them.
Fixture: [`refs.cpp`](../../internal/engine/testdata/repos/cpp_sample/drivers/refs.cpp).

> **Note.** Older C++ code never writes `override` or `final`, so those two specifiers
> are pinned by the fixture above.

## Metal

```metal
#include "Lighting.h"

kernel void scale_values(device float *values [[buffer(0)]],
                         uint index [[thread_position_in_grid]]) {
  values[index] = scaled(values[index]);
}
```

```
symbol Sources/Lib.scale_values   Sources/Lib/Shaders.metal:3
       props: symbol_kind=function, language=metal, metal_stage=kernel, root=metal
       calls: Sources/Lib.scaled
```

Metal is read with the C++ grammar once its address spaces, stage keywords and attributes
are blanked out in place. It is a pass of its own: a shader and a C++ function never
resolve into each other, except through a header both include.

| You write | enola stores |
|---|---|
| `kernel`, `vertex`, `fragment`, `[[stitchable]]`, `[[visible]]`, `[[mesh]]`, `[[object]]`, `[[intersection(…)]]` | `metal_stage`, and `root=metal`: the host loads the function by name, so it is an entry point and not dead code |
| `template [[host_name("mul_f32")]] kernel …` | the name in the template's `metal_host_names`; a function among its template arguments is one it calls |
| a type named in a function's or a type's lines | a `names` edge to it, when the file declares or includes exactly one type of that name |
| a `.h` only shaders reach, or with attributes or a library only Metal has | a Metal header |
| a `.h` a C, C++ or Objective-C file includes too | a C header; a shader's call into it resolves |
| one name in several `.metal` files of a module | one symbol per file, `name@<path within the module>`; a reference binds to the one its file declares or includes |
| a shader in a SwiftPM target | a symbol of the target's module |
| the standard library (`clamp`, `float4(…)`, `texture.sample`) | nothing |

The Swift code that loads a function is linked to it: see
[Swift](swift.md#metal-functions).

Not read: a kernel that exists only as a macro's expansion, a name the host composes at
run time, buffer and texture bindings, and the Objective-C or C++ code that loads a
function. A shader in an Xcode target's subfolder is in the folder's module, not the
target's.

## Test trees

C and C++ files under a `test/`, `tests/` or `testing/` directory are test code: no
symbols, modules or dependencies of their own. No build tool reserves a directory, so
these are the names the corpus keeps its tests under: a CMake project's unit tests,
the kernel's KUnit `tests/` and `tools/testing/` selftests, an engine's test harness.
`benchmark/` stays production. What the tests call is recovered as `test_ref` facts,
so a function only its tests call reads test-only rather than dead.

Those references are resolved exactly as they were when the tests were indexed. The
test files are parsed in the same extraction as the production ones and resolved
against the production files' declarations, includes and bases, then the
inherited-calls binder runs over that set, so a call on a typed local binds to that
type's method rather than to every method of the name. The production facts resolve
without the tests, and the result is cached with the extraction (its key covers the
test files), so the added cost is parsing the test files. A call to a helper the test
defines is not a reference, unless it is an exported definition of a function a
production header declares (a KUnit helper library), and creating an object names its
constructor and destructor and those of its bases.

## What is deliberately not extracted

- **Preprocessor evaluation.** `#if`/`#ifdef` branches are all parsed; enola does not pick
  a configuration, so facts from mutually exclusive branches can coexist.
- **Template instantiation.** A template is one symbol, not one per instantiation.
- **Virtual dispatch.** A call through a base-class pointer resolves to the declared
  method, not to every override. What makes the limit findable rather than silent is
  that the overrides are marked: `virtual`, `override` and `final` sit on the
  declaration, so the targets dispatch would add can be listed instead of guessed.
  A receiver the extractor cannot type — `shapes[i]->draw()` on a subscripted
  `Shape **` — produces no edge at all rather than a guess; both shapes are in the
  fixture.
- **Linker-level symbol resolution.** Two static functions with the same name in different
  translation units are distinguished by module, not by object file.

---

Measured on real C/C++ repositories — including the Linux kernel: [BENCHMARKS.md](../BENCHMARKS.md).
