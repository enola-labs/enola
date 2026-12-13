package pythonextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

const daoBase = `from sqlalchemy.orm import Query

from app.extensions import db


class BaseDAO:
    model_cls = None

    @classmethod
    def _query(cls) -> Query:
        return db.session.query(cls.model_cls)

    @classmethod
    def find_by_id(cls, value):
        query = cls._query()
        return query.filter(cls.model_cls.id == value).one_or_none()

    @classmethod
    def find_all(cls):
        return db.session.query(cls.model_cls).filter_by(deleted=False).all()

    @classmethod
    def count_rows(cls, session):
        return session.query(cls.model_cls).count()

    @classmethod
    def first_of(cls, rows):
        return rows.filter(active=True).first()

    @classmethod
    def named(cls, registry):
        return registry.query("x").first()

    @classmethod
    def _filtered(cls, query):
        return query

    @classmethod
    def find_by_ids(cls, ids):
        query = cls._query()
        query = cls._filtered(query)
        return query.all()

    @classmethod
    def words(cls, text):
        query = text.split()
        return query.count("x")

    @classmethod
    def counted(cls):
        query = cls._query()
        return query.count("x")
`

const daoChart = `from app.daos.base import BaseDAO


class ChartDAO(BaseDAO):
    def own(self):
        return 1
`

const daoUser = `from app.daos.chart import ChartDAO


def lookup(ids):
    out = []
    for i in ids:
        out.append(ChartDAO.find_by_id(i))
    return out


def declared():
    return ChartDAO.own(None)


def missing():
    return ChartDAO.nowhere_at_all()
`

// A classmethod called through a subclass that inherits it is written as the
// subclass's member, so the inherited-calls binder can find it through the bases; a
// query run on a Query built from a session is I/O.
func TestInheritedClassMemberAndQueryChain(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"app/__init__.py":      "",
		"app/extensions.py":    "db = None\n",
		"app/daos/__init__.py": "",
		"app/daos/base.py":     daoBase,
		"app/daos/chart.py":    daoChart,
		"app/user.py":          daoUser,
	})
	lookup := pySym(t, ff, "app/user.lookup")
	if !hasCall(lookup, "app/daos/chart.ChartDAO.find_by_id") {
		t.Errorf("lookup calls %v, want app/daos/chart.ChartDAO.find_by_id for the binder", callTargets(lookup))
	}
	if got := pyStrings(lookup.PropAny("calls_in_loop")); !slices.Contains(got, "app/daos/chart.ChartDAO.find_by_id") {
		t.Errorf("lookup calls_in_loop = %v, want the slash member", got)
	}
	if !hasCall(pySym(t, ff, "app/user.declared"), "app/daos/chart.ChartDAO.own") {
		t.Errorf("a declared member keeps its symbol")
	}
	// A member no ancestor declares is written the same way; the binder leaves it.
	if !hasCall(pySym(t, ff, "app/user.missing"), "app/daos/chart.ChartDAO.nowhere_at_all") {
		t.Errorf("missing calls %v", callTargets(pySym(t, ff, "app/user.missing")))
	}

	for _, name := range []string{"BaseDAO.find_by_id", "BaseDAO.find_all", "BaseDAO.count_rows", "BaseDAO.find_by_ids"} {
		if !pyIO(pySym(t, ff, name)) {
			t.Errorf("%s must be performs_io: it runs a query", name)
		}
	}
	// `first` on something not built from a session, `query` on something not named
	// a session, a local never bound to a Query, and a terminal name called with an
	// argument on a local are no query.
	for _, name := range []string{"BaseDAO.first_of", "BaseDAO.named", "BaseDAO.words", "BaseDAO.counted"} {
		if pyIO(pySym(t, ff, name)) {
			t.Errorf("%s must not be performs_io", name)
		}
	}
}

func hasCall(f facts.Fact, target string) bool {
	return f.HasRelation(facts.RelCalls, target)
}

func callTargets(f facts.Fact) []string {
	var out []string
	for _, r := range f.Relations {
		if r.Kind == facts.RelCalls {
			out = append(out, r.Target)
		}
	}
	return out
}

const queryLoop = `from app.extensions import db


def per_id(ids):
    out = []
    for i in ids:
        out.append(db.session.query(Chart).filter_by(id=i).first())
    return out


def once(i):
    return db.session.query(Chart).filter_by(id=i).first()


def words(lines):
    for line in lines:
        line.split().count("x")
`

// A query run in a loop is named in the in-loop lists as the Query member, and the
// resolve pass classes it as I/O; one outside a loop adds nothing there.
func TestQueryRunInALoopIsNamed(t *testing.T) {
	ff := extractPyRepo(t, map[string]string{
		"app/__init__.py":   "",
		"app/extensions.py": "db = None\n",
		"app/run.py":        queryLoop,
	})
	perID := pySym(t, ff, "app/run.per_id")
	if got := pyStrings(perID.PropAny("calls_in_scaling_loop")); !slices.Contains(got, "sqlalchemy.orm.Query.first") {
		t.Errorf("per_id calls_in_scaling_loop = %v, want sqlalchemy.orm.Query.first", got)
	}
	if got := pyStrings(perID.PropAny("io_calls")); !slices.Contains(got, "sqlalchemy.orm.Query.first") {
		t.Errorf("per_id io_calls = %v, want sqlalchemy.orm.Query.first", got)
	}
	if got := pyStrings(pySym(t, ff, "app/run.once").PropAny("calls_in_loop")); len(got) != 0 {
		t.Errorf("once calls_in_loop = %v, want none", got)
	}
	if got := pyStrings(pySym(t, ff, "app/run.words").PropAny("calls_in_loop")); slices.Contains(got, "sqlalchemy.orm.Query.count") {
		t.Errorf("words calls_in_loop = %v: a str count is no query", got)
	}
}
