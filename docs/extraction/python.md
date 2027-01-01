# Python — what enola extracts

Parsed with tree-sitter. Detected by any `.py` file, by `pyproject.toml`, `setup.py`,
`requirements.txt`, `Pipfile`, `pytest.ini`, `mypy.ini`, `tox.ini` or `setup.cfg`, or by
a node contract file named `contract.yaml` or `contract.yml`, at any depth, outside
`site-packages`, `__pycache__`, `.venv` and `venv`. A repository holding only node
contracts under other file names has no Python signal, and its contracts are not read.

Fixtures: [`python_sample`](../../internal/engine/testdata/repos/python_sample/) ·
[`python_flask_sample`](../../internal/engine/testdata/repos/python_flask_sample/) ·
[`py_fastapi_multirepo`](../../internal/engine/testdata/repos/py_fastapi_multirepo/) ·
[`py_grpc_multirepo`](../../internal/engine/testdata/repos/py_grpc_multirepo/)

## At a glance

| You write | enola stores | Kind |
|---|---|---|
| a package directory | one module per directory | `module` |
| `def`, `class`, `async def` | a symbol with `symbol_kind`, `exported`, `cyclomatic` | `symbol` |
| `import` / `from … import` | a dependency tagged `internal` / `external` / `stdlib` | `dependency` |
| a call inside a `for` / `while` | the callee in `calls_in_loop` / `calls_in_scaling_loop` | props |
| `@app.get("/x")`, `@router.post("/y")` | a server route **at its composed runtime path** | `route` |
| `app.include_router(r, prefix="/p")` | folds `/p` onto every route that router declares | — |
| `@app.route` / `Blueprint` (Flask) | one route per HTTP method the decorator lists | `route` |
| SQLAlchemy models | an entity with its table name | `storage` |
| a `.proto` service + generated stub | both sides of a gRPC edge | `route` |
| a SQL statement in a string | each table it names, with `depends_on` from the function that holds or refers to it, which lists it in `reads_tables` or `writes_tables` | `storage` |
| a node contract's `event_bus` topics | a topic per direction, with `subscribes` / `publishes` edges | `storage` |
| a node contract's `db_io` tables | a table reference, with `depends_on` from the contract and its only handler | `storage` |
| module-level statements | a `file_ref` carrying the call edges | `file_ref` |
| `tests/`, `test_*.py`, `conftest.py` | a reference-only `test_ref` | `test_ref` |

## Modules, symbols and calls

A class or function declared under a module-level `if`/`else` or `try`/`except` (one
per LLM provider, a version check) is a symbol of the module, from its first declaration,
so importers link to it. It is not one when an import in the same statement binds its name
(`try: from fast import Parser` / `except ImportError: class Parser`): the name means the
import, and the definition is its fallback. `if TYPE_CHECKING:` and
`if __name__ == "__main__":` declare nothing.

An internal import with one exact source origin points to that `.py` file, or to
the package's `__init__.py`. The dependency carries `target_file`, and its exported
`target_id` names a `file_ref` in that file, including empty package initializers.
File references also carry imports so traversal and reverse impact follow chains
of imported files. Directory modules still provide the package-level view.
Missing origins, namespace packages without an initializer, and names shared by
several source roots get no physical file link, unless one of those roots holds the
importing file: a script's own directory is first on its `sys.path`, so a module copied
into several script directories is the importer's own copy, for calls too. Beyond that,
this does not execute Python or choose a runtime `sys.path` order; imported declarations
and calls resolve separately. A directory with its own `pyproject.toml`, `setup.py` or
`setup.cfg` is a project: a file outside it reaches its packages and the modules at its
root, `src/`, `lib/` or `python/`, and not a bare module deeper inside, so a plugin's
`provider/acme.py` is not what `import acme` means in the project beside it.
A `src/` that holds an `__init__.py` by mistake is still where imports start:
`from shop.pay import Pay` is `src/shop/pay.py`, at the repository's root or beside a
project file. Not when code of that project imports `src` itself, and a name the project
declares as a dependency stays the library's.
An import inside a function binds its name in that function. Another function reads the
name only when nothing else in the file binds it and every function importing it means the
same thing, which is how a lazily loaded module-level name works. `import a.b` is used as
`a.b.f()`, and a relative import of a name a package re-exports is the definition.
A name a package re-exports wins over a submodule of the same name: beside `models/Entry.py`,
`from .models import Entry` is the class `models/__init__.py` imports from it.
A package's `from .mod import *` re-exports every public name `mod` defines (not one
starting with `_`; `__all__` is not read). An explicit import of the same name in the
package wins, and a name two star imports of the package both define is not bound.
A dotted name reaches a package's re-export only through the package itself or a module of
it: `pkg.mod.Name` where the file of module `pkg.mod` exists, or where nothing in the
repository is at its path (a module the package installs at runtime, as a deprecation shim
does). Through a
class (`pkg.mod.Cls.run`), a variable, or a subpackage, the name is not the package's like-named
re-export.
An ordinary module re-exports too: what it imports at module level can be imported from it,
through any chain of modules. An import inside a function or under `if TYPE_CHECKING:` is no
attribute of the module and is not followed.
A base class is resolved the same way: `class S(Base)` after `from .models import Base` is the
class the package re-exports.
So are its members: with `from .User import User` in `models/__init__.py`, `user.rename()` on
an instance and `User.id` are the class's, not the module `models/User.py`'s. An attribute
the class body assigns (`id = 1`, an enum member) has no symbol of its own, and a read of it
through the class is a `names` edge to the class: it constructs nothing, so the class's I/O
does not reach the reader. One the class inherits is left for the inherited-calls binder.
The same member reached through its module — `chart.ChartDAO.find_all()` after
`from app.daos import chart` — is recorded as the class's, exactly as through
`ChartDAO` imported by name. Only that exact `mod.Cls` receiver is: a longer
chain through the class (`chart.ChartDAO.objects.filter()`, or a nested name
through `ChartDAO` itself) records nothing, and neither does a receiver no
import binds. A CONSTANT_CASE second name (no lowercase letter) is taken for a
module constant unless the module defines or re-exports a class by that name, so a
method called on it (`settings.SQL_CONN.lower()`) records nothing; one called on a
module-level name with a declared type (`COMMS: Decoder`) is that type's method.
Any other capitalized name reads as a class: a star import or a module
`__getattr__` can supply one the module's own definitions do not list, so a
capitalized module instance (`settings.Session.remove()`) is still recorded as a
member of a class by that name.
A bare call inside a method is bound as Python looks the name up: a local, an import, a
module-level definition. A method body does not see its class's scope, so `refresh(token)`
inside `TokenView.refresh` is the imported or module `refresh`, never the method itself;
the method is reached as `self.refresh()` or `cls.refresh()`. In the class body, outside
any method, a bare name is the class's own member.
`super().save()` in a method, or `super(Cls, self).save()` naming the method's own class
(`super(type(self), self)` and `super(self.__class__, self)` are read as naming it),
calls the first class after it in its method resolution order (C3, as Python orders
bases, in the order the class statement writes them) that declares `save`, found by the
inherited-calls binder across files. A base outside the repository, or one whose import
could not be resolved, ends the search with no edge, since it may declare the method
itself; `object`, `Generic`, `Protocol` and `ABC` do not. So a class that lists a
library base before its own (`class V(LoginRequiredMixin, BaseView)`) gets no edge from
`super().dispatch()`, even when the library base does not declare `dispatch` and the call
reaches `BaseView`: enola cannot read the library, and the library base declaring the
method (`Thread.__init__`, a declarative model base's `__init__`, a filter's `filter`) is
the more common case. A base another member of a cluster declares is
[followed there](#code-of-another-repository).
A file whose path collides with a symbol name also gets no file endpoint: for
example, `def py()` in `app/db.py` is already named `app/db.py`. Repeated import
sites remain separate dependency records and share one import edge on the file reference.

Modules are directories, so `app/handlers/sqlalchemy` is its own module rather than part
of `app`:

```
module  app
module  app/handlers
module  app/handlers/sqlalchemy
module  app/handlers/tools

symbol  app/api.handler        app/api.py:6
        props: symbol_kind=function, exported=true, cyclomatic=1
        --calls--> app/db.get_user
        --declares--> app
```

Loop props work as they do in [Go](go.md#loops-for-n1-hunting) — `app/db.get_path` carries
`loop_count=1, loop_depth=1, calls_in_scaling_loop=[app/db.get_user]`, which is the N+1
candidate set.

Python also recognises a loop fixed by name (`for p in RESERVED_PREFIXES`, `for s in
DagRunState`, `range(MAX_RETRIES)`), an inner loop reached through the outer element
(`for dag in dags: for task in dag.tasks`), and a batch loop (`for chunk in chunked(ids,
500)`, a three-argument `range`, a `while` that fetches a page and drains it). The rules
are in [the index](README.md#loops-what-counts-as-nesting).

### Receivers

A method call binds through the declared type of its receiver. Besides a typed parameter
or local, `self.x` and a call with a return annotation, a receiver is typed when it is:

- a module-level name assigned once from a constructor or with an annotation
  (`registry = Repo()`), called in its own module, imported by name (absolutely or
  relatively, `from .base import registry`) or reached through its module
  (`base.registry.get_one()`). A method its type inherits binds to the base class's. A name the module binds anywhere else (in a
  block, a loop, a tuple, an import, a def, or a function's `global` write) keeps only
  an annotated type. One a parameter or local hides has none, unless the local is handed
  the import under its own name (`apps = model._meta.apps`, `getattr(mod, "apps")`) or a
  call in the file passes the import to that parameter;
- an attribute or property of a typed value (`h.client.fetch()`, `h.repo.get_one()` with
  `h: Holder`), by what the class declares it holds there, up to three attributes deep.
  An attribute assigned two types has none, and one read through the class itself
  (`Holder.client`) is not followed;
- a construction (`Repo().get_one()`, `models.Repo().run()`). A capitalized function is
  typed by its return annotation, never by its name, and a builtin by nothing.

A function without a return annotation whose every `return` constructs the same class
(`return AllRepositories(session)`) returns that class, so a call on its result binds too.
A generator, a bare `return`, or two classes give it no type.

### What a local holds

A call on a local binds to a method of the local's type, which comes from its annotation,
a constructor (`r = Repo()`), or the return annotation of the function or method it was
assigned from. A method annotated `-> Self` (`typing` or `typing_extensions`), or unannotated
and returning `self` or `cls(...)`, returns the class it is called on:
`repo = Repo.from_session(s)` is a `Repo` even when a base class declares `from_session`.
The target of `with X() as x` is what `X.__enter__` returns (`__aenter__` for `async with`),
by its annotation or because it returns `self`; when `X` declares neither, `x` has no type.
A loop or comprehension variable takes the element type of a declared list, and of a list,
tuple or set literal whose elements are all constructed as one class
(`for r in [Repo(), Repo()]`), directly or through a local assigned once from such a literal
and never added to. A name bound to different types has none.

### Constructed classes

`Cart()`, `raise CartError()` and a class passed as a value (`map(Cart, xs)`) are
`instantiates` edges to the class, found through local names, then imports (aliases,
relative imports and re-exports included), then the file's own definitions. At module
level, and through a module (`pkg.cart.Cart()`), the edge is a `calls` edge. A class from
outside the repository, or a name nothing binds (a star import), keeps the name as written
and links to nothing: it is not guessed from the short name. A name a parameter or local
hides has no edge. A module-level `OldError = MoneyError` names the class: constructing,
calling, extending or patching `OldError`, there or in a module that imports it, links
`MoneyError`, under the rules of an alias in a [node contract](#callable-values-and-configured-entry-points).

A class picked at runtime from a dict of classes is every class the dict holds:

```python
table = {Kind.a: AMigrator, Kind.b: BMigrator}   # in the function, or at module level
ctor = table.get(kind, None)                      # or table[kind]
migrator = ctor(**args)                           # or table[kind](...), table.get(kind)(...)
migrator.migrate()
```

The construction `instantiates` `AMigrator` and `BMigrator`, and `migrator.migrate()`
`calls` `AMigrator.migrate` and `BMigrator.migrate`; one a class inherits is found through its
bases, as for any typed receiver. The edges are plain ones, like the calls fanned out to the
implementors of an abstract method. The binding is narrow: the dict is a literal assigned
once, with at least two values, every value names a class of the repository (one function,
constant, library class or `**spread` among them binds nothing), a `.get` default is `None`
or a class, and every local in the chain is assigned once. A dict imported from another
module is not followed.

A function picked at runtime from a dict of functions is every function the dict holds:

```python
HANDLERS = {"sample": _sample, "batch": jobs.run_batch}   # in the function, or at module level
handler = HANDLERS.get(kind)                              # or HANDLERS[kind]
if handler is not None:
    return handler(payload)                               # or HANDLERS[kind](...), HANDLERS.get(kind)(...)
```

The call `calls` `_sample` and `jobs.run_batch`, plain edges like the class registry's. The
rule is the class registry's, except that one value is enough: the dict is a literal assigned
once, every value names a function or method of the repository (a module function, an
imported one, `mod.f` through an imported module, or `self.m` for a method of the enclosing
class), a `.get` default is `None` or one more such function, and the local the pick is held
in is assigned once. One value that is not (a class, a library function, a lambda) or a
`**spread` binds nothing. A dict whose values are all classes is the class registry's and
is not read as one of functions.

Every such call site is recorded on the calling function in `dispatch_sites`, sorted by
line, bound or not, so a reviewer can follow each target from the key that selects it:

- `line`: the line of the call.
- `registry`: the dict's name as written.
- `key`: the key expression at the call site, as written (`kind`).
- `targets`: one entry per value, ordered by key: `key` as written in the literal
  (`"sample"`), `value` as written (`_sample`), and `target`, the symbol it resolves to,
  present only when the value is a function of the repository. A `.get` default comes
  after the pairs with `default: true` and no `key`; a `**spread` comes last with
  `spread: true` and no `key` or `target`.
- `guarded`: whether a test of the picked local, or, for a pick called in place, of the
  dict (`if kind in HANDLERS:`), stands before the call: the call sits in a branch of an
  `if` (or a conditional expression, or right of an `and`) whose test names it, or after
  an `if` of the same or an enclosing block that names it and leaves
  (`if handler is None: raise ...`). What the test checks is not read.
- `resolution`: `resolved` when the call is bound to every target, `unresolved` when the
  rule binds nothing (a value that is no function of the repository, or a spread).

A dict none of whose values is a function of the repository is no dispatch table and has
no record. A call in module-level code, outside any function, is neither bound nor
recorded.

### Module-level code is not lost

Python does real work at import time, and those calls belong to no function. They are
recorded on a `file_ref` — an edge carrier that is not itself architecture:

```
file_ref  app/mcp_server.py   --calls--> app/mcp_server.health_check
                              --calls--> app/mcp_server.list_users_tool
                              --calls--> app/mcp_server.quickstart_prompt
```

Without this, an MCP tool registered by a decorator at module scope has no caller and
reads as dead code.

### Test references

`tests/**`, `test_*.py` and `conftest.py` are ignored for indexing and recovered as
`test_ref`:

```
test_ref  tests/test_app.py   --calls--> app/api.handler
                              --calls--> app/tested_only.verify_checksum
```

Test recovery emits references only; test-defined symbols and routes stay out of
the production graph. Imports of functions defined or re-exported by `__init__.py`
resolve to their production definitions. They are resolved against the symbols the
production pass emitted, so a call through a chain of re-exports (`app.add()` with
`app/__init__.py` and `app/api/add/__init__.py` each handing it on) reaches the function,
and a method or attribute read through a re-exported class is the class's. Notebooks
resolve the same way. Receiver-typed methods that need a global production index can
still go unresolved in this pass.

A path a test replaces is named, not called: `patch("shop.till.close")`, `patch.dict`,
`patch.multiple` and `monkeypatch.setattr("shop.till.close", fake)` give a `names` edge to
the function, so a test that swaps it out can be told from one that calls it.

With the test files indexed (an ignore list without them), each test and fixture `injects`
the pytest fixtures it takes, so a change to what a fixture calls reaches the tests that
use the fixture. It takes one by a parameter without a default or by `usefixtures`, and
the fixture is looked up where pytest looks: the test's class, its file, then the
`conftest.py` of its directory and of each one above. `@pytest.fixture(name="till")` is
known by that name, and a parameter `parametrize` fills takes no fixture unless it passes
the value on with `indirect`. Not linked: a fixture of a plugin or of another repository,
one imported into a test file, one a base class declares, one used only through `autouse`,
and `request.getfixturevalue()`.

### Code of another repository

What code calls, constructs, names or extends by importing it from outside its repository
is listed in its `outside_refs` prop. In a [cluster](../CLUSTERS.md) each entry that
another loaded repository declares becomes a relation too, spelled as the caller imports
it (`moneylib.round_up`), whose `target_id` is the declaration. The name is followed as an
import follows it: through what `__init__.py` re-exports, through a module that only
imports it, and for a method through the class's bases. A class member with no symbol of
its own (`Currency.EUR`, a method of a library base) is a `names` relation to the class.

Nothing is guessed. A package that two loaded repositories install, or that the caller's
own repository installs, links nothing, and neither does a path no declaration answers. A
function of the same name in the caller's repository is not used by such a call.

A method inherited from a class of another repository is linked as well: `self.archive()`
and `super().total()` in a subclass, and a call on a subclass from outside. A `super()`
call stops at a base no loaded repository declares, since that base may have the method. A
module-level alias of a class (`ReceiptError = MoneyError`, also under `if TYPE_CHECKING:`)
is followed to the class. Not linked yet: a constant, a package that is a single file or
has no `__init__.py`, and a call through an attribute that only the other repository's
class declares (`self.bus.publish()`).

### Callable values and configured entry points

Callback defaults, fallback expressions such as `processor or default_processor`,
and callable metadata such as `hostname.__module__` contribute references. Literal
`getattr(imported_module, "function_name")` does too; computed names remain unresolved.
Fallback, metadata and literal reflection uses carry `names` edges: traversal and
dead-code detection see them, while call counts and coupling do not treat these
reads as invocations. Uppercase fallback constants are not constructor calls.

Plain Python strings support both dotted paths and `module:factory` notation.
Factory strings must resolve to a declared symbol; colon-delimited data such as
`en:Japan` does not become a call to an unresolved symbol.
YAML string values, INI/CFG values and single-handler Docker `CMD`/`ENTRYPOINT`
arrays can also name entry points. Configuration references must resolve to a
symbol present in the snapshot. Prose, YAML keys, interpolated paths, missing
symbols and external modules do not become configuration reference edges.

A YAML node contract is read where any configuration file is: under a directory the
ignore globs keep. The default globs drop build output by directory name at any depth,
`**/build/**` and `**/target/**` among them, so a contract under `src/target/` is not
read and a step naming it stays unresolved.

A YAML node contract (top-level `name` and `node_type`) whose
`workflow_coordination.workflow_definition.execution_graph.nodes` steps name
other contracts by `step_config.node` `depends_on` each contract it runs. A step
links only when exactly one other contract in the workflow's own repository declares
that name. Every step, linked or not, is recorded in the workflow's `workflow_steps`
prop: `index` (position in `nodes`), `line`, `step_id` (the `node_id`, when given),
`target` as written, `resolution` and the sorted `candidates` declaring the name.
The candidates are the contracts of the workflow's own repository only, also in a
multi-repo snapshot. `resolution` is `resolved`, `ambiguous` (several contracts in
the repository declare the name, all listed, even when no other repository declares
it), `self` (the workflow runs itself) or `unresolved` (no contract in the
repository declares it: a misspelling and a contract in another repository look
the same here). A workflow none of whose steps resolves still has a `file_ref`.
In a multi-repo snapshot each `unresolved` step, and only those, is looked up among
the contracts the other repositories declare and recorded in `cross_repo_steps`,
which tells the two apart. A step its own repository resolved, or found ambiguous,
is final: what other repositories declare does not change it, and it has no
`cross_repo_steps` entry ([facts schema](../schema/facts.md#test_ref--file_ref)).
A step's record also lists, in `directory_hints`, each node contract in a directory
named exactly what the step runs that declares another name (`path`, `declares`):
the trace a rename leaves when the directory keeps the old name. A hint is for a
reviewer. It is not a candidate and changes no resolution or link; the key is absent
when there is no hint.
Every node contract has a `file_ref` carrying the name it declares in
`contract_name`, even one that names no code and that nothing in its repository
runs, so a step in another repository can be matched to it.

A node contract may declare its handler by separate keys of one mapping instead of
`module:Class` notation: `handler: {module, class}`, `handler: {module, name}` or
`handler_routing.handlers[].handler: {module, name}`. The contract `calls`
`module.class` when that is a symbol in the snapshot, one edge per distinct class. A
class named by a module-level alias (`HandlerOld = HandlerNew`, assigned once) links the
class it binds, declared or imported there, with that class as `target`. A class the
module only imports, through any chain of modules, is the class that declares it, unless
the module assigns that name as well. An alias does not resolve when anything else may
rebind it: a `del`, an import, a tuple, loop, `with` or conditional target, a `match` capture, a `:=` in a
default, annotation or base class, a `global` write or a later star import naming it, or a class name that a
function writes as a `global` or that more than one statement binds before the alias.
Keys are paired only within one mapping, and the same keys under any other mapping
(`input_model`, for example) name no handler. Every such mapping is recorded in the
contract's `handler_refs` prop: `path` (where the mapping is), `line`, `module`,
`class`, `resolution` and, when resolved, `target`. `resolution` is `resolved`,
`unresolved` (no module, no class, or no such symbol) or `ambiguous` (`class` and
`name` both written and different, recorded in `name`; it links neither).

Each entry of a node contract's `event_bus.subscribe_topics` and
`event_bus.publish_topics` is a topic: a `storage` fact with `storage_kind` `topic` and
`source` `node-contract`, which the contract `subscribes` to or `publishes`. Only those
two lists declare one. A topic named in a description, or by a routing entry and not by
`subscribe_topics`, creates none. Names match exactly, and the same name in two
contracts is one topic, with a fact in each file.

A handler class `subscribes` to a topic only where the contract says so:

- every `handler_routing.handlers[]` entry names the same handler: it receives every
  subscribed topic;
- the entries name several handlers: the handler of an entry whose own `topic` is the
  subscribed one receives it. A topic no entry names stays on the contract, and which
  handler gets it is not guessed;
- the contract has no routing entries: its root `handler` receives every topic. Beside
  entries the root handler receives none, since it may be a part the routed handler
  calls in process.

A handler that does not resolve leaves the topic on the contract. The contract does not
say which handler sends what it publishes, so `publishes` is always the contract's.

Each entry of a node contract's `db_io.db_tables` is a table it uses: a `storage` fact with
`storage_kind` `table_reference` and `source` `node-contract`, named after the table alone,
with the declared `schema`, `database` (the entry's `database_ref`) and `access` as props.
The contract `depends_on` it and lists it in `reads_tables`, `writes_tables` or, for
`read_write`, both. A contract that routes to one handler says that handler does the work,
so its class gets the same relation and lists. With several handlers, or one that does not
resolve, only the contract is linked. It is what the contract declares, not what the code
was seen to do. A table named like a top-level package is listed without the relation, which
would name the package.

`identity_io.db_tables` is read the same way. `access` is one or more of `read`, `write`,
`insert`, `update` and `delete` joined by underscores (`read_insert`): `read` is a read, the
rest are writes, and a value with any other word gives no direction. A contract's
`state_io.table` is one table it both reads and writes: the framework loads and saves the
row, so no SQL names it. A table named by several of these sections is one table. A name
written `${env.VAR:default}` is the default, with the variable in the `name_env` prop, since
a deployment can override it; a variable with no default names no table.

A SQL statement written in a string gives a `storage` fact per table and operation in the
file: `table` for `CREATE` and `ALTER`, `table_reference` for the rest, named after the
table alone, with `operation` and `schema` as props. The string has to be a statement from
its first word on, with the verb in one case, so "Select a file from the list" is none. A
query is read across implicit concatenation, `+` and f-strings, and through constants of
the same module or class (`f"INSERT INTO {TABLE}"`, `self.query`), and belongs to the
innermost function that holds it or refers to the constant. Not read, rather than guessed:
a table name that is a parameter, a local variable, a constant of another file or part of a
longer name (`events_{day}`), and queries built by `.format()` or a query builder. A
function that only defines a table (`CREATE`, `ALTER`) has the relation and neither list.
No table either: the copy a migration makes to rebuild one (`CREATE TABLE temporary_task`,
later `RENAME TO task`), a role after `REVOKE`, the changed rows of a trigger (named in the SQL, or by a
`referencingNewTableAs` option in TypeScript), and the
system catalogs of PostgreSQL, MySQL, SQLite and Oracle.
Tests and notebooks are not read for this.

Markdown document and heading symbols remain in the architectural graph but are
excluded from dead-code candidates and their population. Public APIs still need
external-consumer and compatibility checks before removal.

## Routes — FastAPI router factories and `include_router`

The dominant FastAPI idiom builds the router *inside* a function and nests the handlers
as inner `def`s. Walking module-level statements never reaches those decorators, so a
module-level walk finds no routes in this file at all:

```python
# api/routers/search.py — the paths here are leaves
def get_search_router() -> APIRouter:
    router = APIRouter()

    @router.get("/results")
    async def results():
        return []

    @router.post("/")
    async def search(payload: dict):
        return {}

    return router
```

```python
# api/client.py — the mount is in a different file
app = FastAPI()
app.include_router(get_search_router(), prefix="/api/v1/search", tags=["search"])
```

The composed paths are what get stored:

```
route  /api/v1/search/results   api/routers/search.py:12   props: framework=fastapi, method=GET
route  /api/v1/search           api/routers/search.py:16   props: framework=fastapi, method=POST
```

Note the second one: a router's `"/"` route under a `/api/v1/search` mount is
`/api/v1/search`, not `/api/v1/search/`. Prefix folding runs repo-wide, so the factory
and the mount can live anywhere.

A TypeScript client in the same cluster then resolves against those paths:

```
route  /api/v1/search/results   web/src/api.ts:5    props: role=client, framework=fetch
route  /api/v1/search           web/src/api.ts:17   props: role=client, framework=axios

service acme  props: edge_coverage=[{edge_type: http_client, detected: 2, resolved: 2, unresolved: 0}]
```

## Routes — Flask

```python
@app.route("/users", methods=["GET", "POST"])
def users(): ...

@app.route("/health")
def health(): ...
```

```
route  /users    app.py:16   props: framework=flask, method=GET,  handler=app.users
route  /users    app.py:16   props: framework=flask, method=POST, handler=app.users
route  /health   app.py:22   props: framework=flask, method=GET,  handler=app.health
```

One fact per method, not one per decorator — because `GET /users` and `POST /users` are
different endpoints with different clients, and an unused-route finding on one must not
be masked by traffic on the other. Blueprints, `MethodView` classes and their registered
prefixes are handled the same way (`views.HealthView.version`, `views.ping`).

## gRPC

```
route  /users.v1.UserService/GetUser   proto/users/v1/users.proto   props: role=server, source=grpc-proto
route  /users.v1.UserService/GetUser   client.py                    props: role=client, source=py-grpc-client
dependency client -> server            props: type=cross_repo, via=[grpc], confidence=verified
```

`confidence=verified`, because both sides are matched through a declared contract rather
than a string comparison.

## Kafka topics

```python
consumer = AIOKafkaConsumer("orders", topics.REFUNDS)    # subscribes to both
consumer.subscribe(["orders"])                           # subscribes
await producer.send_and_wait(settings.orders_topic, v)   # publishes
producer.produce(topic="orders", value=v)                # publishes
```

The clients of kafka-python, aiokafka and confluent-kafka are read, and the function around a
call `publishes` or `subscribes` to the topic, as in [Java](java.md#kafka-topics). At module
level it is the file that does.

A call counts when its receiver is a client: a name or attribute of `self` that a client's
constructor or type annotation is given to, one imported from the module that builds it, or,
in a file that imports a client, one called a producer or consumer. The topic is resolved like
a computed route path: literals, f-strings and sums of constants, constants of other modules,
the declared defaults of a settings class. A local or an attribute of `self` counts when it is
assigned once. The default of `os.getenv("TOPIC", "orders")` is marked `topic_from`
`env_default`, and so is a literal given when the variable is not set. A parameter names
nothing, nor does a name that is bound again: by a second assignment, a loop, `global` in a
function or `names.TOPIC = …` in another file.

## Jupyter notebooks

A notebook (`.ipynb`, outside `.ipynb_checkpoints/`) declares nothing: its code
cells are read as one reference fact for the file, `notebook: true`.

- What its cells call in the repository's own modules is resolved like a test's
  references, so a helper only notebooks use is not dead code.
- What its queries read: in a cell holding a `SELECT` (a query string, a
  `%%sql` or `%%bigquery` cell), each qualified table after `FROM` or `JOIN`
  (`` `project.dataset.table` ``, `dataset.table`, a placeholder project such as
  `{project}.marts.orders`) is a `depends_on` edge to the table's own name, the
  last segment, which is how a dbt model's built table and a BI view name it. The
  tables are listed in `reads_tables`, a list. A bare one-segment name (a CTE, an alias)
  and a Python `from a.b import c` name nothing.

## What is deliberately not extracted

- **Routes whose path is not a literal.** `@app.get(PREFIX + path_var)` is skipped rather
  than guessed.
- **Dynamic mounts.** `include_router` with a computed prefix leaves the sub-router's
  routes at their bare paths rather than dropping them, so they stay visible and show up
  as unresolved client edges.
- **Runtime registration.** Routes added by a plugin loader or a metaclass at import time
  are not traced.
- **Duck typing and `getattr` dispatch.** A call through `getattr(obj, name)` resolves to
  nothing rather than to every candidate.

---

Measured on real Python repositories: [BENCHMARKS.md](../BENCHMARKS.md).
