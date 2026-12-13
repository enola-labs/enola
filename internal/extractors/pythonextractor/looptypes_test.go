package pythonextractor

import (
	"slices"
	"testing"
)

func TestPyElemType(t *testing.T) {
	imports := map[string]string{"Job": "app/jobs.Job", "Ext": ""}
	tests := []struct{ ann, want string }{
		{"list[Job]", "app/jobs.Job"},
		{"List[Job]", "app/jobs.Job"},
		{"Sequence[Job] | None", "app/jobs.Job"},
		{"Optional[Iterable[Job]]", "app/jobs.Job"},
		{"set[Job]", "app/jobs.Job"},
		{"tuple[Job, ...]", "app/jobs.Job"},
		{`list["Job"]`, "app/jobs.Job"},
		{"list[Job | None]", "app/jobs.Job"},
		// No one element type, or none of the repository's.
		{"list[Job | Task]", ""},
		{"tuple[Job, Job]", ""},
		{"dict[str, Job]", ""},
		{"list[list[Job]]", ""},
		{"list[Ext]", ""},
		{"list[str]", ""},
		{"Job", ""},
		{"list", ""},
	}
	for _, tt := range tests {
		if got := pyElemType(tt.ann, "app/run", imports); got != tt.want {
			t.Errorf("pyElemType(%q) = %q, want %q", tt.ann, got, tt.want)
		}
	}
}

const loopTypesModels = `class TaskInstance:
    def set_state(self, state, session):
        session.merge(self)
        session.flush()

    def describe(self):
        return "ti"


class Other:
    def set_state(self, state):
        return state
`

const loopTypesRunner = `from app.models import TaskInstance, Other

TI = TaskInstance


def enqueue(task_instances: list[TI], session) -> None:
    task_instances = [ti for ti in task_instances if ti.describe()]
    for ti in task_instances:
        ti.set_state(None, session=session)


def direct(items: "Sequence[TaskInstance]", session):
    for item in sorted(items):
        item.set_state(None, session=session)
    for item in items:
        item.set_state(None, session=session)


def mixed(items: list[TaskInstance | Other], session):
    for item in items:
        item.set_state(None)


def rebound(items: list[TaskInstance], session):
    items = load()
    for item in items:
        item.set_state(None, session=session)


def two_lists(tis: list[TaskInstance], others: list[Other], session):
    for x in tis:
        x.set_state(None, session=session)
    for x in others:
        x.set_state(None)


def untyped(items, session):
    for item in items:
        item.set_state(None, session=session)


def aliased(ti: TI, session):
    ti.set_state(None, session=session)
`

// A loop over a name declared as a list of T binds its variable to a T, and a
// module-level alias names its class in an annotation.
func TestLoopVariableTakesTheDeclaredElementType(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"app/__init__.py": "",
		"app/models.py":   loopTypesModels,
		"app/runner.py":   loopTypesRunner,
	})
	const setState = "app/models.TaskInstance.set_state"

	for _, name := range []string{"runner.enqueue", "runner.direct"} {
		f := pySym(t, ff, name)
		if !pyCallsTo(f, "models.TaskInstance.set_state") {
			t.Errorf("%s must call TaskInstance.set_state; relations: %v", name, f.Relations)
		}
		if got := pyStrings(f.PropAny("calls_in_loop")); !slices.Contains(got, setState) {
			t.Errorf("%s calls_in_loop = %v, want %s", name, got, setState)
		}
	}
	if f := pySym(t, ff, "runner.aliased"); !pyCallsTo(f, "models.TaskInstance.set_state") {
		t.Errorf("ti: TI must resolve through TI = TaskInstance; relations: %v", f.Relations)
	}

	// A union element, a rebound list, a variable over two element types and an
	// unannotated list give the variable no type.
	for _, name := range []string{"runner.mixed", "runner.rebound", "runner.two_lists", "runner.untyped"} {
		f := pySym(t, ff, name)
		if pyCallsTo(f, "models.TaskInstance.set_state") || pyCallsTo(f, "models.Other.set_state") {
			t.Errorf("%s must not type its loop variable; relations: %v", name, f.Relations)
		}
	}
}
