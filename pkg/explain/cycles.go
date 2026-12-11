package explain

import (
	"fmt"
	"regexp"
	"strconv"

	"github.com/enola-labs/enola/pkg/plain"
)

// cycleTitle reads the cycles explainer's title, "Cyclic dependency detected (13
// directories, no file cycle)". The suffix is absent where files were not checked.
var cycleTitle = regexp.MustCompile(`^Cyclic dependency detected \((\d+) (\w+)(, (no )?file cycle)?\)`)

// cycleSentence is the summary's line about cycles: how many groups, how many modules
// they span, and whether files loop behind them. Whether files loop is the part that
// decides how bad it is: directories that import each other with no file doing so are
// coupled, and cannot be moved or split apart alone, but nothing breaks when the code
// loads.
func cycleSentence(r *Report) string {
	level := r.CycleLevel
	if level == "" {
		level = "modules"
	}
	head := plain.Plural(r.Cycles, "circular dependency", "circular dependencies")
	if r.CycleMembers > 0 {
		if r.Cycles == 1 {
			head = fmt.Sprintf("1 circular dependency: a group of %d %s that depend on each other in a loop", r.CycleMembers, level)
		} else {
			head = fmt.Sprintf("%d circular dependencies: separate groups of %s that depend on each other in a loop, %d %s in all",
				r.Cycles, level, r.CycleMembers, level)
		}
	} else {
		head += ": modules that depend on each other in a loop"
	}
	switch {
	case r.CycleFilesMeasured == r.Cycles && r.FileCycles == 0:
		return head + ". No file imports itself back through them, so nothing breaks as the code loads; they cannot be moved or split apart on their own."
	case r.FileCycles == r.Cycles:
		behind := "it"
		if r.Cycles > 1 {
			behind = "each"
		}
		return head + ", with files importing each other in a loop behind " + behind +
			", which can leave a module half loaded when another imports it."
	case r.FileCycles > 0:
		return head + fmt.Sprintf(". In %d of them files import each other in a loop too, which can leave a module half loaded when another imports it.", r.FileCycles)
	}
	return head + ", so none of them can be changed or tested on its own."
}

// addCycle counts one cycle's members and whether files loop behind it, from its title.
func (r *Report) addCycle(title string) {
	m := cycleTitle.FindStringSubmatch(title)
	if m == nil {
		return
	}
	if n, err := strconv.Atoi(m[1]); err == nil {
		r.CycleMembers += n
	}
	switch {
	case r.CycleLevel == "":
		r.CycleLevel = m[2]
	case r.CycleLevel != m[2]:
		// Cycles of directories in one language and packages in another.
		r.CycleLevel = "modules"
	}
	if m[3] != "" {
		r.CycleFilesMeasured++
		if m[4] == "" {
			r.FileCycles++
		}
	}
}
