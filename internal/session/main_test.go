package session

import (
	"os"
	"testing"
)

// The cache keyfile is found via XDG_CONFIG_HOME; without this a real
// ~/.config/harmos/<source>.key leaks into tests and breaks the unlock.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "harmos-test-config")
	if err != nil {
		panic(err)
	}
	_ = os.Setenv("XDG_CONFIG_HOME", dir)
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
