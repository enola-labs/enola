package server_test

import (
	"context"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/locate"
)

// TestLocateDescriptionNamesEveryStatus keeps the tool description's list of stamp
// statuses in step with the checker: an agent reads the description to learn what it
// must handle, and a status missing from it reads as an error.
func TestLocateDescriptionNamesEveryStatus(t *testing.T) {
	s := startInMemory(t)
	res, err := s.cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, tool := range res.Tools {
		if tool.Name != "locate" {
			continue
		}
		for _, st := range []string{locate.StatusCurrent, locate.StatusRewritten, locate.StatusMoved,
			locate.StatusPresent, locate.StatusGone, locate.StatusAmbiguous} {
			if !strings.Contains(tool.Description, st) {
				t.Errorf("the locate description does not name the %q status: %q", st, tool.Description)
			}
		}
		return
	}
	t.Fatal("no locate tool registered")
}
