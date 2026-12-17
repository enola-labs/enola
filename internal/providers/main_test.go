package providers

import (
	"os"
	"testing"

	"github.com/enola-labs/enola/internal/testutil/fakeprovider"
)

// TestMain removes the fake provider program the tests built.
func TestMain(m *testing.M) {
	code := m.Run()
	fakeprovider.Cleanup()
	os.Exit(code)
}
