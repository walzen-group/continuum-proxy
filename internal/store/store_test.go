package store_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/walzen-group/continuum-proxy/internal/store"
)

func TestWrite_PrivateReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "file")
	for _, v := range []string{"old value", "new"} {
		if err := store.Write(path, []byte(v)); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(path)
		if err != nil || string(b) != v {
			t.Fatal(string(b), err)
		}
		st, err := os.Stat(path)
		if err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0600 {
			t.Fatal(st, err)
		}
	}
}
