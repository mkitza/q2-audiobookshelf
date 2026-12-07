package q2

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWriteFile covers the atomic write the spec asks for: a failed write leaves the previous
// content intact under the real name, a successful one replaces it whole.
func TestWriteFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A directory sitting where the temp file goes makes the write fail after the old file exists.
	if err := os.Mkdir(path+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(path, []byte("new")); err == nil {
		t.Fatal("the write should have failed")
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "old" {
		t.Fatalf("failed write changed the file: %q, %v", b, err)
	}
	if err := os.Remove(path + ".tmp"); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(path, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if b, err = os.ReadFile(path); err != nil || string(b) != "new" {
		t.Fatalf("successful write lost content: %q, %v", b, err)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("the temp file stayed behind: %v", err)
	}
}

// TestLoggerRotation covers the log's cap: past Max the file starts again, keeping one older file.
func TestLoggerRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.txt")
	l := &Logger{Path: path, Max: 64}
	line := strings.Repeat("x", 30) + "\n"
	for i := 0; i < 5; i++ {
		if n, err := l.Write([]byte(line)); err != nil || n != len(line) {
			t.Fatalf("write %d: %d, %v", i, n, err)
		}
	}
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Fatalf("no rotated file: %v", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > 64+len(line) { // one line over the cap before the next rotation
		t.Fatalf("the log grew past its cap: %d bytes", len(b))
	}
}
