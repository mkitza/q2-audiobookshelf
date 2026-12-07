package main

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"q2-audiobookshelf/internal/q2spot"
)

// startApp starts the app on a temp card with its sockets in a temp dir (a Unix socket's path is
// short on macOS) and runs its loop, as the firmware would, returning the loop's done channel.
func startApp(t *testing.T, idle int) (*app, options, chan struct{}) {
	t.Helper()
	card := t.TempDir()
	socks, err := os.MkdirTemp("/tmp", "q2abs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(socks) })
	o := options{dir: filepath.Join(card, ".audiobookshelf"), card: card,
		statusFile: filepath.Join(socks, "state"), browse: filepath.Join(socks, "b.sock"),
		control: filepath.Join(socks, "c.sock")}
	if idle != 15 { // a config.json with the test's own idle timeout: the wait is shortened, not slept
		b, _ := json.Marshal(settings{IdleMinutes: idle})
		if err := os.MkdirAll(o.dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(o.dir, "config.json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a, err := start(o)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { a.run(); close(done) }()
	t.Cleanup(func() { a.shutdown(); <-done })
	for end := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if c, err := net.Dial("unix", o.browse); err == nil { // listening, not just bound
			c.Close()
			break
		}
		if time.Now().After(end) {
			t.Fatal("no browse socket")
		}
	}
	return a, o, done
}

// ask sends one Q2SPOT/1 request the way the firmware's worker does: write, shut the write side,
// read to EOF, and read the reply's frame (id, status, message, cursor) back.
func ask(t *testing.T, path, id, op string) (status, message string) {
	t.Helper()
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte("Q2SPOT/1\n" + id + "\t" + op + "\n")); err != nil {
		t.Fatal(err)
	}
	if err := c.(*net.UnixConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4096)
	n, err := c.Read(buf)
	if err != nil && n == 0 {
		t.Fatal(err)
	}
	lines := strings.SplitN(strings.TrimSuffix(string(buf[:n]), "\n"), "\n", 3)
	if len(lines) < 2 || lines[0] != q2spot.Version {
		t.Fatalf("reply %q", buf[:n])
	}
	f := strings.Split(lines[1], "\t")
	if len(f) < 3 || f[0] != id {
		t.Fatalf("reply header %q", lines[1])
	}
	return f[1], f[2]
}

func TestMenuReplies(t *testing.T) {
	_, o, _ := startApp(t, 15)
	if status, _ := ask(t, o.browse, "1", "menu"); status != q2spot.OK {
		t.Fatalf("menu status %q", status)
	}
}

func TestUnknownOpFailsAtOnce(t *testing.T) {
	_, o, _ := startApp(t, 15)
	status, _ := ask(t, o.browse, "7", "download")
	if status != q2spot.Unsupported {
		t.Fatalf("unknown op status %q", status)
	}
}

// TestShutdownTidies covers the clean exit: the state file and both sockets are gone afterwards,
// so no firmware wait runs to its limit for a file this app left behind.
func TestShutdownTidies(t *testing.T) {
	a, o, done := startApp(t, 15)
	a.shutdown()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the loop did not return after shutdown")
	}
	for _, f := range []string{o.statusFile, o.browse, o.control} {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Fatalf("%s stayed behind", f)
		}
	}
}

func TestIdleEndsTheApp(t *testing.T) {
	a, _, done := startApp(t, 1) // one minute: the wait is shortened, not slept
	a.mu.Lock()
	a.used = time.Now().Add(-2 * time.Minute)
	a.mu.Unlock()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the app did not end itself after the idle timeout")
	}
}

func TestIdleExitDecides(t *testing.T) {
	now := time.Now()
	cases := []struct {
		used     time.Time
		minutes  int
		working  bool
		wantExit bool
	}{
		{now.Add(-16 * time.Minute), 15, false, true},
		{now.Add(-14 * time.Minute), 15, false, false},
		{now.Add(-16 * time.Minute), 15, true, false}, // work holds the app open
		{now.Add(-16 * time.Minute), 0, false, false}, // 0: never
	}
	for _, c := range cases {
		if got := idleExit(c.used, now, c.minutes, c.working); got != c.wantExit {
			t.Errorf("idleExit(used %v ago, %d min, work %v) = %v", now.Sub(c.used), c.minutes, c.working, got)
		}
	}
}

func TestHostOnly(t *testing.T) {
	token := "eyJhbGciOiJIUzI1NiJ9.part.sig"
	long := "https://abs.example.com/s/item/li_8gch9ve09orgn4fdz8/a%20book%2001.mp3?token=" + token
	got := hostOnly(long)
	if got != "abs.example.com" {
		t.Fatalf("hostOnly = %q", got)
	}
	if strings.Contains(got, token) || strings.Contains(got, "token") {
		t.Fatalf("the token reached the log line: %q", got)
	}
	if hostOnly("not a url") != "(url)" {
		t.Fatalf("hostless url: %q", hostOnly("not a url"))
	}
}
